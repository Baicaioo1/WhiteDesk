#ifndef WHITEDESK_MAC_VIDEO_BRIDGE_H
#define WHITEDESK_MAC_VIDEO_BRIDGE_H

#include <stdint.h>
#include <stddef.h>

typedef struct {
    uint32_t display_id;
    int32_t  pt_x, pt_y, pt_w, pt_h;
    int32_t  cap_w, cap_h;
    int32_t  primary;
} wd_mac_display_t;

int  wd_mac_has_screen_permission(void);
int  wd_mac_probe_screen_permission(void);
int  wd_mac_request_screen_permission(int *out_fast_denied);
void wd_mac_open_screen_settings(void);
int  wd_mac_list_displays(wd_mac_display_t *out, int max_count);
int  wd_mac_current_cursor_id(void);

// Hardware H.264 ScreenCaptureKit + VideoToolbox encoder
void *wd_h264cap_open(uint32_t display_id, int width, int height, int fps, int bitrate, char *err_buf, size_t err_cap);
void  wd_h264cap_set_rate(void *handle, int fps, int bitrate);
int   wd_h264cap_next(void *handle, int wait_ms, int force_idr,
                      uint8_t **out_data, int *out_len, int *out_key,
                      double *out_cap_ms, double *out_enc_ms);
void  wd_h264cap_close(void *handle);

// BGRA ScreenCaptureKit fallback capturer (for lossless tile mode)
void *wd_bgracap_open(uint32_t display_id, int width, int height, char *err_buf, size_t err_cap);
int   wd_bgracap_capture(void *handle, uint8_t *dst, int dst_len, int *out_unchanged);
void  wd_bgracap_close(void *handle);

// Hardware H.264 VideoToolbox decoder -> CALayer IOSurface
void *wd_h264sink_create(void *ca_layer_ptr);
int   wd_h264sink_reset(void *handle, int width, int height);
int   wd_h264sink_decode(void *handle, const uint8_t *au, int au_len,
                         double *out_dec_ms, double *out_paint_ms);
void  wd_h264sink_close(void *handle);

// Self-test verifying end-to-end 1-13-1 (sRGB/BT.709) H.264 encode/decode color accuracy.
int   wd_mac_selftest_h264_color(char *err_buf, size_t err_cap);

#endif
