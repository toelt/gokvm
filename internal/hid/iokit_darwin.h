#ifndef GOKVM_IOKIT_DARWIN_H
#define GOKVM_IOKIT_DARWIN_H

#include <stdint.h>
#include <stddef.h>

#define GOKVM_MAX_STR 256
#define GOKVM_MAX_USAGE_PAIRS 32
#define GOKVM_MAX_REPORT_LEN 64

typedef struct {
    uint16_t usage_page;
    uint16_t usage;
} gokvm_usage_pair_t;

typedef struct {
    uint16_t vendor_id;
    uint16_t product_id;
    char product[GOKVM_MAX_STR];
    char transport[GOKVM_MAX_STR];
    char serial_number[GOKVM_MAX_STR];
    char physical_unique_id[GOKVM_MAX_STR];
    uint64_t location_id;
    uint16_t primary_usage_page;
    uint16_t primary_usage;
    int max_input_report_size;
    int max_output_report_size;
    int max_feature_report_size;
    int usage_pair_count;
    gokvm_usage_pair_t usage_pairs[GOKVM_MAX_USAGE_PAIRS];
} gokvm_device_info_t;

typedef struct gokvm_hid_device gokvm_hid_device_t;

// Enumerate HID devices matching vendor_id (0 matches all vendors).
// Caller must free *out_devices with free().
int gokvm_hid_enumerate(uint16_t vendor_id, gokvm_device_info_t **out_devices, int *out_count);

// Open a specific HID device in non-exclusive mode matching vendor_id, product_id,
// location_id, and optionally serial_number / physical_unique_id.
// Returns 0 on success, or non-zero IOReturn error code (or -1 if not found).
int32_t gokvm_hid_open(
    uint16_t vendor_id,
    uint16_t product_id,
    uint64_t location_id,
    const char *serial_number,
    const char *physical_unique_id,
    gokvm_hid_device_t **out_dev
);

// Write an output report. data[0] is the report ID when report IDs are used.
// Returns 0 on success, or IOReturn error code.
int32_t gokvm_hid_write(gokvm_hid_device_t *dev, const uint8_t *data, size_t len);

// Read the next input report with a timeout in milliseconds.
// Returns > 0 (bytes read), 0 (timeout), -2 (device removed), -3 (closed).
int gokvm_hid_read(gokvm_hid_device_t *dev, uint8_t *out_buf, size_t out_cap, int timeout_ms);

// Close and free an open HID device.
void gokvm_hid_close(gokvm_hid_device_t *dev);

#endif
