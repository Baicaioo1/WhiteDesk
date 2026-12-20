#ifndef WHITEDESK_COCOA_BRIDGE_H
#define WHITEDESK_COCOA_BRIDGE_H

#include <stdint.h>

// Font presets matching Windows launcher.go
enum {
    WDFontTitle    = 0,
    WDFontSection  = 1,
    WDFontBody     = 2,
    WDFontBodyBold = 3,
    WDFontCaption  = 4,
    WDFontMono     = 5,
};

enum {
    WDAlignLeft   = 0,
    WDAlignCenter = 1,
    WDAlignRight  = 2,
};

// ---- Launcher & App Lifecycle ----
void wd_ui_notify_existing_instance(void);
void wd_ui_init_and_run(int start_in_tray, const uint8_t *icon_bgra, int icon_px);
void wd_ui_invalidate(void);
void wd_ui_show_launcher(void);
void wd_ui_hide_launcher(void);
void wd_ui_quit(void);

void wd_ui_set_tray_status(const char *status_text, int host_on, int auto_on);
void wd_ui_set_update_menu_state(int auto_check, int suppress_prompt);
void wd_ui_set_launcher_pos(int x, int y, int has_pos);
void wd_ui_set_pw_field(const char *pw);
void wd_ui_set_addr_field(const char *addr);
void wd_ui_set_conn_pw_field(const char *pw);
void wd_ui_get_connect_inputs(char **out_addr, char **out_pw);

// Called ONLY inside goLauncherPaint during -[WDCanvasView drawRect:]
void wd_canvas_blit_bgra(const uint8_t *bgra, int phys_w, int phys_h, double logical_w, double logical_h);
void wd_canvas_draw_text(const char *text, double x, double y, double w, double h,
                         int font_kind, uint8_t r, uint8_t g, uint8_t b, int align);

void wd_ui_alert(const char *title, const char *message, int is_error);
int  wd_ui_confirm(const char *title, const char *message);
int  wd_ui_choice(const char *title, const char *message, const char *btn1, const char *btn2);
int  wd_ui_choice3(const char *title, const char *message, const char *btn1, const char *btn2, const char *btn3);
int  wd_ui_update_dialog(const char *title, const char *subtitle, const char *notes,
                         const char *primary_btn, const char *secondary_btn,
                         int *io_auto_check, int *io_suppress_prompt);
int  wd_ui_prompt_text(const char *title, const char *message, const char *initial, char **out_text);
int  wd_ui_popup_menu(const char *items_spec);
void wd_ui_open_folder(const char *path);
void wd_ui_open_url(const char *url);
void wd_ui_progress_open(const char *title, const char *message);
void wd_ui_progress_set(const char *message, int percent);
void wd_ui_progress_close(void);

// ---- Remote Viewer Window ----
int   wd_viewer_create(int viewer_id, const char *title, int remote_w, int remote_h,
                       int mode, int fps, int cmd_mode, const char *preset,
                       int has_bounds, int bx, int by, int bw, int bh, int maximized);
void *wd_viewer_get_video_layer(int viewer_id);
void  wd_viewer_set_title(int viewer_id, const char *title);
void  wd_viewer_fit_remote(int viewer_id, int remote_w, int remote_h);
void  wd_viewer_apply_size_preset(int viewer_id, const char *preset, int remote_w, int remote_h);
void  wd_viewer_toggle_maximize(int viewer_id);
void  wd_viewer_draw_bgra(int viewer_id, const uint8_t *bgra, int width, int height);
void  wd_viewer_set_cursor(int viewer_id, int cursor_id);
void  wd_viewer_set_monitors(int viewer_id, const char *mon_lines, int current_idx);
void  wd_viewer_update_checks(int viewer_id, int mode, int fps, int cmd_mode, const char *preset);
void  wd_viewer_close(int viewer_id);

// ---- Go Callbacks ----
extern void goLauncherPaint(int phys_w, int phys_h, double scale, int focused_field, uint8_t *pixel_buf);
extern int  goLauncherMouseMove(int lx, int ly);
extern void goLauncherMouseDown(int lx, int ly);
extern void goLauncherMouseUp(int lx, int ly);
extern void goLauncherRightClick(int lx, int ly);
extern void goLauncherMouseLeave(void);
extern void goLauncherScroll(int delta);
extern void goLauncherOnPwChanged(char *new_pw);
extern void goLauncherOnAddrChanged(char *new_addr);
extern void goLauncherOnConnPwManualEdit(void);
extern void goLauncherOnSubmitConnect(char *addr, char *pw);
extern void goLauncherOnTrayAction(int action); // 1=toggleHost, 2=toggleAuto, 3=openInbox, 4=windowActivated, 5=checkUpdate, 6=toggleAutoUpdate, 7=toggleSuppressUpdate
extern void goLauncherCancelUpdate(void);
extern void goLauncherOnWindowMoved(int x, int y);
extern void goLauncherOnQuitApp(void);

extern void goViewerOnMouseMove(int viewer_id, int view_x, int view_y, int view_w, int view_h);
extern void goViewerOnMouseButton(int viewer_id, int btn, int down, int view_x, int view_y, int view_w, int view_h);
extern void goViewerOnWheel(int viewer_id, int delta, int horiz);
extern void goViewerOnKey(int viewer_id, uint16_t mac_keycode, int up);
extern void goViewerOnFocus(int viewer_id, int focused);
extern void goViewerOnDropFiles(int viewer_id, char *paths_joined, int view_x, int view_y, int view_w, int view_h);
extern void goViewerOnMenuAction(int viewer_id, int action, int param);
extern void goViewerOnPresetAction(int viewer_id, char *preset);
extern void goViewerOnBoundsChanged(int viewer_id, int x, int y, int w, int h, int maximized, int user_resized);
extern void goViewerOnClosed(int viewer_id);

#endif
