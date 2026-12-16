#ifndef WHITEDESK_MAC_SYS_BRIDGE_H
#define WHITEDESK_MAC_SYS_BRIDGE_H

#include <stdint.h>
#include <stddef.h>

int  wd_mac_has_input_permission(void);
void wd_mac_request_input_permission(void);
void wd_mac_open_input_settings(void);

void wd_mac_mouse_move(double gx, double gy);
void wd_mac_mouse_button(int btn, int down);
void wd_mac_mouse_wheel(int delta, int horiz);
void wd_mac_key_event(uint16_t mac_keycode, int up);

// Clipboard (NSPasteboard)
int64_t wd_mac_clip_change_count(void);
int     wd_mac_clip_read(char **out_files_joined, char **out_text,
                         uint8_t **out_png, int *out_png_len);
int     wd_mac_clip_write_files(const char *files_joined);
int     wd_mac_clip_write_text(const char *text);
int     wd_mac_clip_write_png(const uint8_t *png_data, int png_len);

// Power / Wake
void wd_mac_wake_display(void);
void wd_mac_keep_awake(int active);

// Window hit-test for smart file drop (returns malloc'd owner name or "__DESKTOP__")
char *wd_mac_window_owner_at_point(double gx, double gy);

#endif
