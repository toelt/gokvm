#include "iokit_darwin.h"

#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/hid/IOHIDKeys.h>
#include <IOKit/hid/IOHIDManager.h>
#include <IOKit/hid/IOHIDDevice.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>
#include <sys/time.h>
#include <errno.h>

#define REPORT_QUEUE_CAP 64

typedef struct {
    uint8_t data[GOKVM_MAX_REPORT_LEN];
    size_t len;
} report_slot_t;

struct gokvm_hid_device {
    IOHIDManagerRef mgr;
    IOHIDDeviceRef dev;
    uint8_t *callback_buf;
    size_t callback_buf_len;

    pthread_t thread;
    int thread_started;
    CFRunLoopRef runloop;

    pthread_mutex_t mu;
    pthread_cond_t cond;
    int ready;
    int runloop_exited;
    int removed;
    int closed;

    report_slot_t queue[REPORT_QUEUE_CAP];
    int head;
    int tail;
    int count;
};

static int get_int_prop(IOHIDDeviceRef dev, CFStringRef key, int64_t *out) {
    CFTypeRef ref = IOHIDDeviceGetProperty(dev, key);
    if (!ref || CFGetTypeID(ref) != CFNumberGetTypeID()) {
        return 0;
    }
    int64_t val = 0;
    if (!CFNumberGetValue((CFNumberRef)ref, kCFNumberSInt64Type, &val)) {
        return 0;
    }
    *out = val;
    return 1;
}

static void get_str_prop(IOHIDDeviceRef dev, CFStringRef key, char *buf, size_t cap) {
    buf[0] = '\0';
    CFTypeRef ref = IOHIDDeviceGetProperty(dev, key);
    if (!ref || CFGetTypeID(ref) != CFStringGetTypeID()) {
        return;
    }
    CFStringGetCString((CFStringRef)ref, buf, (CFIndex)cap, kCFStringEncodingUTF8);
}

static void fill_device_info(IOHIDDeviceRef dev, gokvm_device_info_t *info) {
    memset(info, 0, sizeof(*info));

    int64_t val = 0;
    if (get_int_prop(dev, CFSTR(kIOHIDVendorIDKey), &val)) info->vendor_id = (uint16_t)val;
    if (get_int_prop(dev, CFSTR(kIOHIDProductIDKey), &val)) info->product_id = (uint16_t)val;
    if (get_int_prop(dev, CFSTR(kIOHIDLocationIDKey), &val)) info->location_id = (uint64_t)val;
    if (get_int_prop(dev, CFSTR(kIOHIDPrimaryUsagePageKey), &val)) info->primary_usage_page = (uint16_t)val;
    if (get_int_prop(dev, CFSTR(kIOHIDPrimaryUsageKey), &val)) info->primary_usage = (uint16_t)val;
    if (get_int_prop(dev, CFSTR(kIOHIDMaxInputReportSizeKey), &val)) info->max_input_report_size = (int)val;
    if (get_int_prop(dev, CFSTR(kIOHIDMaxOutputReportSizeKey), &val)) info->max_output_report_size = (int)val;
    if (get_int_prop(dev, CFSTR(kIOHIDMaxFeatureReportSizeKey), &val)) info->max_feature_report_size = (int)val;

    get_str_prop(dev, CFSTR(kIOHIDProductKey), info->product, sizeof(info->product));
    get_str_prop(dev, CFSTR(kIOHIDTransportKey), info->transport, sizeof(info->transport));
    get_str_prop(dev, CFSTR(kIOHIDSerialNumberKey), info->serial_number, sizeof(info->serial_number));
    get_str_prop(dev, CFSTR(kIOHIDPhysicalDeviceUniqueIDKey), info->physical_unique_id, sizeof(info->physical_unique_id));

    CFTypeRef pairs_ref = IOHIDDeviceGetProperty(dev, CFSTR(kIOHIDDeviceUsagePairsKey));
    if (pairs_ref && CFGetTypeID(pairs_ref) == CFArrayGetTypeID()) {
        CFArrayRef arr = (CFArrayRef)pairs_ref;
        CFIndex n = CFArrayGetCount(arr);
        for (CFIndex i = 0; i < n && info->usage_pair_count < GOKVM_MAX_USAGE_PAIRS; i++) {
            CFTypeRef elem = CFArrayGetValueAtIndex(arr, i);
            if (!elem || CFGetTypeID(elem) != CFDictionaryGetTypeID()) continue;
            CFDictionaryRef dict = (CFDictionaryRef)elem;
            CFTypeRef up = CFDictionaryGetValue(dict, CFSTR(kIOHIDDeviceUsagePageKey));
            CFTypeRef u = CFDictionaryGetValue(dict, CFSTR(kIOHIDDeviceUsageKey));
            int32_t up_val = 0, u_val = 0;
            if (up && CFGetTypeID(up) == CFNumberGetTypeID()) {
                CFNumberGetValue((CFNumberRef)up, kCFNumberSInt32Type, &up_val);
            }
            if (u && CFGetTypeID(u) == CFNumberGetTypeID()) {
                CFNumberGetValue((CFNumberRef)u, kCFNumberSInt32Type, &u_val);
            }
            info->usage_pairs[info->usage_pair_count].usage_page = (uint16_t)up_val;
            info->usage_pairs[info->usage_pair_count].usage = (uint16_t)u_val;
            info->usage_pair_count++;
        }
    }
}

static CFDictionaryRef create_vendor_match(uint16_t vendor_id) {
    if (vendor_id == 0) {
        return NULL;
    }
    int32_t vid = (int32_t)vendor_id;
    CFNumberRef num = CFNumberCreate(kCFAllocatorDefault, kCFNumberSInt32Type, &vid);
    const void *keys[1] = { CFSTR(kIOHIDVendorIDKey) };
    const void *vals[1] = { num };
    CFDictionaryRef dict = CFDictionaryCreate(
        kCFAllocatorDefault,
        keys,
        vals,
        1,
        &kCFTypeDictionaryKeyCallBacks,
        &kCFTypeDictionaryValueCallBacks
    );
    CFRelease(num);
    return dict;
}

int gokvm_hid_enumerate(uint16_t vendor_id, gokvm_device_info_t **out_devices, int *out_count) {
    *out_devices = NULL;
    *out_count = 0;

    IOHIDManagerRef mgr = IOHIDManagerCreate(kCFAllocatorDefault, kIOHIDOptionsTypeNone);
    if (!mgr) {
        return -1;
    }

    CFDictionaryRef match = create_vendor_match(vendor_id);
    IOHIDManagerSetDeviceMatching(mgr, match);
    if (match) CFRelease(match);

    // Note: IOHIDManagerCopyDevices works even without opening the manager for read-only property enumeration.
    CFSetRef dev_set = IOHIDManagerCopyDevices(mgr);
    if (!dev_set) {
        CFRelease(mgr);
        return 0;
    }

    CFIndex count = CFSetGetCount(dev_set);
    if (count == 0) {
        CFRelease(dev_set);
        CFRelease(mgr);
        return 0;
    }

    IOHIDDeviceRef *refs = (IOHIDDeviceRef *)calloc((size_t)count, sizeof(IOHIDDeviceRef));
    gokvm_device_info_t *infos = (gokvm_device_info_t *)calloc((size_t)count, sizeof(gokvm_device_info_t));
    if (!refs || !infos) {
        free(refs);
        free(infos);
        CFRelease(dev_set);
        CFRelease(mgr);
        return -1;
    }

    CFSetGetValues(dev_set, (const void **)refs);
    for (CFIndex i = 0; i < count; i++) {
        fill_device_info(refs[i], &infos[i]);
    }

    free(refs);
    CFRelease(dev_set);
    CFRelease(mgr);

    *out_devices = infos;
    *out_count = (int)count;
    return 0;
}

static void input_report_cb(
    void *context,
    IOReturn result,
    void *sender,
    IOHIDReportType type,
    uint32_t report_id,
    uint8_t *report,
    CFIndex report_len
) {
    (void)result;
    (void)sender;
    (void)type;
    (void)report_id;

    gokvm_hid_device_t *d = (gokvm_hid_device_t *)context;
    if (!d || !report || report_len <= 0) return;

    size_t copy_len = (size_t)report_len;
    if (copy_len > GOKVM_MAX_REPORT_LEN) {
        copy_len = GOKVM_MAX_REPORT_LEN;
    }

    pthread_mutex_lock(&d->mu);
    if (d->count == REPORT_QUEUE_CAP) {
        // Drop oldest report if ring buffer is full.
        d->head = (d->head + 1) % REPORT_QUEUE_CAP;
        d->count--;
    }
    memcpy(d->queue[d->tail].data, report, copy_len);
    d->queue[d->tail].len = copy_len;
    d->tail = (d->tail + 1) % REPORT_QUEUE_CAP;
    d->count++;
    pthread_cond_signal(&d->cond);
    pthread_mutex_unlock(&d->mu);
}

static void removal_cb(void *context, IOReturn result, void *sender) {
    (void)result;
    (void)sender;
    gokvm_hid_device_t *d = (gokvm_hid_device_t *)context;
    if (!d) return;

    pthread_mutex_lock(&d->mu);
    d->removed = 1;
    pthread_cond_broadcast(&d->cond);
    pthread_mutex_unlock(&d->mu);

    CFRunLoopStop(CFRunLoopGetCurrent());
}

static void *runloop_thread(void *arg) {
    gokvm_hid_device_t *d = (gokvm_hid_device_t *)arg;
    CFRunLoopRef rl = CFRunLoopGetCurrent();
    CFRetain(rl);

    IOHIDDeviceScheduleWithRunLoop(d->dev, rl, kCFRunLoopDefaultMode);
    IOHIDDeviceRegisterInputReportCallback(
        d->dev,
        d->callback_buf,
        (CFIndex)d->callback_buf_len,
        input_report_cb,
        d
    );
    IOHIDDeviceRegisterRemovalCallback(d->dev, removal_cb, d);

    pthread_mutex_lock(&d->mu);
    d->runloop = rl;
    d->ready = 1;
    pthread_cond_broadcast(&d->cond);
    pthread_mutex_unlock(&d->mu);

    CFRunLoopRun();

    IOHIDDeviceRegisterInputReportCallback(d->dev, d->callback_buf, (CFIndex)d->callback_buf_len, NULL, NULL);
    IOHIDDeviceRegisterRemovalCallback(d->dev, NULL, NULL);
    IOHIDDeviceUnscheduleFromRunLoop(d->dev, rl, kCFRunLoopDefaultMode);

    pthread_mutex_lock(&d->mu);
    d->runloop_exited = 1;
    pthread_mutex_unlock(&d->mu);
    return NULL;
}

static int device_matches(
    IOHIDDeviceRef dev,
    uint16_t vendor_id,
    uint16_t product_id,
    uint64_t location_id,
    const char *serial_number,
    const char *physical_unique_id
) {
    gokvm_device_info_t info;
    fill_device_info(dev, &info);

    if (info.vendor_id != vendor_id || info.product_id != product_id) {
        return 0;
    }
    if (serial_number && serial_number[0] != '\0') {
        if (strcmp(info.serial_number, serial_number) != 0) {
            return 0;
        }
    }
    if (physical_unique_id && physical_unique_id[0] != '\0') {
        if (strcmp(info.physical_unique_id, physical_unique_id) != 0) {
            return 0;
        }
    }
    if (location_id != 0 && info.location_id != location_id) {
        return 0;
    }
    return 1;
}

int32_t gokvm_hid_open(
    uint16_t vendor_id,
    uint16_t product_id,
    uint64_t location_id,
    const char *serial_number,
    const char *physical_unique_id,
    gokvm_hid_device_t **out_dev
) {
    *out_dev = NULL;

    IOHIDManagerRef mgr = IOHIDManagerCreate(kCFAllocatorDefault, kIOHIDOptionsTypeNone);
    if (!mgr) {
        return -1;
    }

    CFDictionaryRef match = create_vendor_match(vendor_id);
    IOHIDManagerSetDeviceMatching(mgr, match);
    if (match) CFRelease(match);

    CFSetRef dev_set = IOHIDManagerCopyDevices(mgr);
    if (!dev_set) {
        CFRelease(mgr);
        return -1;
    }

    CFIndex count = CFSetGetCount(dev_set);
    IOHIDDeviceRef *refs = (IOHIDDeviceRef *)calloc((size_t)(count > 0 ? count : 1), sizeof(IOHIDDeviceRef));
    if (!refs) {
        CFRelease(dev_set);
        CFRelease(mgr);
        return -1;
    }
    if (count > 0) {
        CFSetGetValues(dev_set, (const void **)refs);
    }

    IOHIDDeviceRef matched = NULL;
    for (CFIndex i = 0; i < count; i++) {
        if (device_matches(refs[i], vendor_id, product_id, location_id, serial_number, physical_unique_id)) {
            matched = refs[i];
            CFRetain(matched);
            break;
        }
    }

    free(refs);
    CFRelease(dev_set);

    if (!matched) {
        CFRelease(mgr);
        return -1;
    }

    IOReturn ret = IOHIDDeviceOpen(matched, kIOHIDOptionsTypeNone);
    if (ret != kIOReturnSuccess) {
        CFRelease(matched);
        CFRelease(mgr);
        return (int32_t)ret;
    }

    gokvm_hid_device_t *d = (gokvm_hid_device_t *)calloc(1, sizeof(gokvm_hid_device_t));
    if (!d) {
        IOHIDDeviceClose(matched, kIOHIDOptionsTypeNone);
        CFRelease(matched);
        CFRelease(mgr);
        return -1;
    }

    int64_t max_in = GOKVM_MAX_REPORT_LEN;
    if (get_int_prop(matched, CFSTR(kIOHIDMaxInputReportSizeKey), &max_in) && max_in > GOKVM_MAX_REPORT_LEN) {
        d->callback_buf_len = (size_t)max_in;
    } else {
        d->callback_buf_len = GOKVM_MAX_REPORT_LEN;
    }
    d->callback_buf = (uint8_t *)calloc(1, d->callback_buf_len);
    if (!d->callback_buf) {
        free(d);
        IOHIDDeviceClose(matched, kIOHIDOptionsTypeNone);
        CFRelease(matched);
        CFRelease(mgr);
        return -1;
    }

    d->mgr = mgr;
    d->dev = matched;
    pthread_mutex_init(&d->mu, NULL);
    pthread_cond_init(&d->cond, NULL);

    if (pthread_create(&d->thread, NULL, runloop_thread, d) != 0) {
        pthread_cond_destroy(&d->cond);
        pthread_mutex_destroy(&d->mu);
        free(d->callback_buf);
        free(d);
        IOHIDDeviceClose(matched, kIOHIDOptionsTypeNone);
        CFRelease(matched);
        CFRelease(mgr);
        return -1;
    }
    d->thread_started = 1;

    pthread_mutex_lock(&d->mu);
    while (!d->ready) {
        pthread_cond_wait(&d->cond, &d->mu);
    }
    pthread_mutex_unlock(&d->mu);

    *out_dev = d;
    return 0;
}

int32_t gokvm_hid_write(gokvm_hid_device_t *dev, const uint8_t *data, size_t len) {
    if (!dev || !data || len == 0) {
        return -1;
    }
    pthread_mutex_lock(&dev->mu);
    int bad = dev->closed || dev->removed;
    pthread_mutex_unlock(&dev->mu);
    if (bad) {
        return -2;
    }

    CFIndex report_id = (CFIndex)data[0];
    const uint8_t *payload = data;
    CFIndex payload_len = (CFIndex)len;
    if (report_id == 0) {
        payload++;
        payload_len--;
    }

    IOReturn ret = IOHIDDeviceSetReport(dev->dev, kIOHIDReportTypeOutput, report_id, payload, payload_len);
    return (int32_t)ret;
}

int gokvm_hid_read(gokvm_hid_device_t *dev, uint8_t *out_buf, size_t out_cap, int timeout_ms) {
    if (!dev || !out_buf || out_cap == 0) {
        return -1;
    }

    struct timeval tv;
    gettimeofday(&tv, NULL);
    struct timespec ts;
    int64_t total_usec = (int64_t)tv.tv_usec + (int64_t)timeout_ms * 1000;
    ts.tv_sec = tv.tv_sec + (time_t)(total_usec / 1000000);
    ts.tv_nsec = (long)((total_usec % 1000000) * 1000);

    pthread_mutex_lock(&dev->mu);
    while (dev->count == 0 && !dev->removed && !dev->closed) {
        int rc = pthread_cond_timedwait(&dev->cond, &dev->mu, &ts);
        if (rc == ETIMEDOUT) {
            pthread_mutex_unlock(&dev->mu);
            return 0;
        }
    }

    if (dev->count > 0) {
        report_slot_t *slot = &dev->queue[dev->head];
        size_t n = slot->len < out_cap ? slot->len : out_cap;
        memcpy(out_buf, slot->data, n);
        dev->head = (dev->head + 1) % REPORT_QUEUE_CAP;
        dev->count--;
        pthread_mutex_unlock(&dev->mu);
        return (int)n;
    }

    int removed = dev->removed;
    pthread_mutex_unlock(&dev->mu);
    return removed ? -2 : -3;
}

void gokvm_hid_close(gokvm_hid_device_t *dev) {
    if (!dev) return;

    pthread_mutex_lock(&dev->mu);
    if (dev->closed) {
        pthread_mutex_unlock(&dev->mu);
        return;
    }
    dev->closed = 1;
    CFRunLoopRef rl = dev->runloop_exited ? NULL : dev->runloop;
    pthread_cond_broadcast(&dev->cond);
    pthread_mutex_unlock(&dev->mu);

    if (rl) {
        CFRunLoopStop(rl);
    }
    if (dev->thread_started) {
        pthread_join(dev->thread, NULL);
    }
    if (dev->runloop) {
        CFRelease(dev->runloop);
        dev->runloop = NULL;
    }

    IOHIDDeviceClose(dev->dev, kIOHIDOptionsTypeNone);
    CFRelease(dev->dev);
    CFRelease(dev->mgr);
    pthread_cond_destroy(&dev->cond);
    pthread_mutex_destroy(&dev->mu);
    free(dev->callback_buf);
    free(dev);
}
