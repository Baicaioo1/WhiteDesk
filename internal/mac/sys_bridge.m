//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <ApplicationServices/ApplicationServices.h>
#import <IOKit/pwr_mgt/IOPMLib.h>
#include <mach/mach_time.h>
#include <stdlib.h>
#include <string.h>
#include "sys_bridge.h"

static void wd_run_on_main_sync(dispatch_block_t block) {
    if ([NSThread isMainThread]) {
        block();
    } else {
        dispatch_sync(dispatch_get_main_queue(), block);
    }
}

int wd_mac_has_input_permission(void) {
    return AXIsProcessTrusted() ? 1 : 0;
}

void wd_mac_open_input_settings(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        NSURL *url = [NSURL URLWithString:@"x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"];
        if (url) {
            [[NSWorkspace sharedWorkspace] openURL:url];
        }
    });
}

void wd_mac_request_input_permission(void) {
    __block Boolean trusted = false;
    wd_run_on_main_sync(^{
        NSDictionary *opts = @{ (__bridge NSString *)kAXTrustedCheckOptionPrompt: @YES };
        trusted = AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)opts);
    });
    if (!trusted) {
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(300 * NSEC_PER_MSEC)), dispatch_get_main_queue(), ^{
            NSURL *url = [NSURL URLWithString:@"x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"];
            if (url) {
                [[NSWorkspace sharedWorkspace] openURL:url];
            }
        });
    }
}

// ---- Input Injection (CGEvent) ----

static CGPoint      g_lastPt = { 400, 300 };
static int          g_btnMask = 0;
static double       g_lastClickMs = 0;
static CGPoint      g_lastClickPt = { -1000, -1000 };
static int          g_lastClickBtn = -1;
static int64_t      g_clickState = 0;
static CGEventFlags g_modFlags = 0;

static double wd_sys_now_ms(void) {
    static mach_timebase_info_data_t tb;
    if (tb.denom == 0) mach_timebase_info(&tb);
    return (double)mach_absolute_time() * (double)tb.numer / (double)tb.denom / 1e6;
}

void wd_mac_mouse_move(double gx, double gy) {
    CGPoint pt = CGPointMake(gx, gy);
    g_lastPt = pt;
    CGEventType t = kCGEventMouseMoved;
    CGMouseButton b = kCGMouseButtonLeft;
    if (g_btnMask & (1 << 0)) {
        t = kCGEventLeftMouseDragged;
        b = kCGMouseButtonLeft;
    } else if (g_btnMask & (1 << 1)) {
        t = kCGEventRightMouseDragged;
        b = kCGMouseButtonRight;
    } else if (g_btnMask & (1 << 2)) {
        t = kCGEventOtherMouseDragged;
        b = kCGMouseButtonCenter;
    }
    CGEventRef ev = CGEventCreateMouseEvent(NULL, t, pt, b);
    if (ev) {
        CGEventSetFlags(ev, g_modFlags);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
}

void wd_mac_mouse_button(int btn, int down) {
    CGEventType t;
    CGMouseButton mb;
    int bit = 0;
    switch (btn) {
    case 0: // proto.BtnLeft
        t = down ? kCGEventLeftMouseDown : kCGEventLeftMouseUp;
        mb = kCGMouseButtonLeft;
        bit = 1 << 0;
        break;
    case 1: // proto.BtnRight
        t = down ? kCGEventRightMouseDown : kCGEventRightMouseUp;
        mb = kCGMouseButtonRight;
        bit = 1 << 1;
        break;
    case 2: // proto.BtnMiddle
        t = down ? kCGEventOtherMouseDown : kCGEventOtherMouseUp;
        mb = kCGMouseButtonCenter;
        bit = 1 << 2;
        break;
    case 3: // proto.BtnX1
        t = down ? kCGEventOtherMouseDown : kCGEventOtherMouseUp;
        mb = (CGMouseButton)3;
        bit = 1 << 3;
        break;
    case 4: // proto.BtnX2
        t = down ? kCGEventOtherMouseDown : kCGEventOtherMouseUp;
        mb = (CGMouseButton)4;
        bit = 1 << 4;
        break;
    default:
        return;
    }

    if (down) {
        g_btnMask |= bit;
        double now = wd_sys_now_ms();
        double dx = fabs(g_lastPt.x - g_lastClickPt.x);
        double dy = fabs(g_lastPt.y - g_lastClickPt.y);
        if (btn == g_lastClickBtn && (now - g_lastClickMs) < 480.0 && dx < 6.0 && dy < 6.0) {
            g_clickState++;
            if (g_clickState > 3) g_clickState = 1;
        } else {
            g_clickState = 1;
        }
        g_lastClickMs = now;
        g_lastClickPt = g_lastPt;
        g_lastClickBtn = btn;
    } else {
        g_btnMask &= ~bit;
    }

    CGEventRef ev = CGEventCreateMouseEvent(NULL, t, g_lastPt, mb);
    if (ev) {
        CGEventSetIntegerValueField(ev, kCGMouseEventClickState, g_clickState > 0 ? g_clickState : 1);
        CGEventSetFlags(ev, g_modFlags);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
}

void wd_mac_mouse_wheel(int delta, int horiz) {
    int32_t px = (int32_t)(delta / 3);
    if (px == 0 && delta != 0) px = (delta > 0) ? 1 : -1;
    int32_t dy = horiz ? 0 : px;
    int32_t dx = horiz ? -px : 0;
    CGEventRef ev = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, dy, dx);
    if (ev) {
        CGEventSetFlags(ev, g_modFlags);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
}

void wd_mac_key_event(uint16_t mac_keycode, int up) {
    CGEventFlags bit = 0;
    switch (mac_keycode) {
    case 0x37: case 0x36: bit = kCGEventFlagMaskCommand;   break;
    case 0x38: case 0x3C: bit = kCGEventFlagMaskShift;     break;
    case 0x3A: case 0x3D: bit = kCGEventFlagMaskAlternate; break;
    case 0x3B: case 0x3E: bit = kCGEventFlagMaskControl;   break;
    }
    if (bit != 0) {
        if (up) g_modFlags &= ~bit;
        else    g_modFlags |= bit;
    }
    CGEventRef ev = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)mac_keycode, up ? false : true);
    if (ev) {
        CGEventSetFlags(ev, g_modFlags);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
}

// ---- Clipboard (NSPasteboard) ----

int64_t wd_mac_clip_change_count(void) {
    __block int64_t cnt = 0;
    wd_run_on_main_sync(^{
        cnt = (int64_t)[[NSPasteboard generalPasteboard] changeCount];
    });
    return cnt;
}

int wd_mac_clip_read(char **out_files_joined, char **out_text,
                     uint8_t **out_png, int *out_png_len) {
    if (!out_files_joined || !out_text || !out_png || !out_png_len) return -1;
    *out_files_joined = NULL;
    *out_text = NULL;
    *out_png = NULL;
    *out_png_len = 0;

    wd_run_on_main_sync(^{
        @autoreleasepool {
            NSPasteboard *pb = [NSPasteboard generalPasteboard];
            for (NSString *t in [pb types]) {
                if ([t isEqualToString:@"org.nspasteboard.ConcealedType"] ||
                    [t isEqualToString:@"org.nspasteboard.TransientType"] ||
                    [t isEqualToString:@"org.nspasteboard.AutoGeneratedType"] ||
                    [t hasPrefix:@"com.agilebits.onepassword"]) {
                    return;
                }
            }
            NSDictionary *opts = @{ NSPasteboardURLReadingFileURLsOnlyKey: @YES };
            NSArray<NSURL *> *urls = [pb readObjectsForClasses:@[[NSURL class]] options:opts];
            if (urls.count > 0) {
                NSMutableArray<NSString *> *paths = [NSMutableArray arrayWithCapacity:urls.count];
                for (NSURL *u in urls) {
                    if (u.isFileURL && u.path.length > 0) {
                        [paths addObject:u.path];
                    }
                }
                if (paths.count > 0) {
                    NSString *joined = [paths componentsJoinedByString:@"\n"];
                    *out_files_joined = strdup(joined.UTF8String);
                    return;
                }
            }

            NSString *str = [pb stringForType:NSPasteboardTypeString];
            if (str != nil && str.length > 0 && str.length <= (4 * 1024 * 1024)) {
                const char *utf8 = str.UTF8String;
                if (utf8 && strlen(utf8) <= (4 * 1024 * 1024)) {
                    *out_text = strdup(utf8);
                }
                return;
            }

            NSData *png = [pb dataForType:NSPasteboardTypePNG];
            if (!png) {
                NSData *tiff = [pb dataForType:NSPasteboardTypeTIFF];
                if (tiff) {
                    NSBitmapImageRep *rep = [NSBitmapImageRep imageRepWithData:tiff];
                    if (rep) {
                        png = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
                    }
                }
            }
            if (png && png.length > 0 && png.length <= (64 * 1024 * 1024)) {
                uint8_t *buf = (uint8_t *)malloc(png.length);
                if (buf) {
                    memcpy(buf, png.bytes, png.length);
                    *out_png = buf;
                    *out_png_len = (int)png.length;
                }
            }
        }
    });
    return 0;
}

int wd_mac_clip_write_files(const char *files_joined) {
    if (!files_joined) return -1;
    NSString *s = [NSString stringWithUTF8String:files_joined];
    __block BOOL ok = NO;
    wd_run_on_main_sync(^{
        @autoreleasepool {
            NSArray<NSString *> *parts = [s componentsSeparatedByString:@"\n"];
            NSMutableArray<NSURL *> *urls = [NSMutableArray arrayWithCapacity:parts.count];
            for (NSString *p in parts) {
                if (p.length > 0) {
                    [urls addObject:[NSURL fileURLWithPath:p]];
                }
            }
            if (urls.count > 0) {
                NSPasteboard *pb = [NSPasteboard generalPasteboard];
                [pb clearContents];
                ok = [pb writeObjects:urls];
            }
        }
    });
    return ok ? 0 : -1;
}

int wd_mac_clip_write_text(const char *text) {
    if (!text) text = "";
    NSString *s = [NSString stringWithUTF8String:text];
    __block BOOL ok = NO;
    wd_run_on_main_sync(^{
        @autoreleasepool {
            NSPasteboard *pb = [NSPasteboard generalPasteboard];
            [pb clearContents];
            ok = [pb setString:(s ?: @"") forType:NSPasteboardTypeString];
        }
    });
    return ok ? 0 : -1;
}

int wd_mac_clip_write_png(const uint8_t *png_data, int png_len) {
    if (!png_data || png_len <= 0) return -1;
    NSData *d = [NSData dataWithBytes:png_data length:(NSUInteger)png_len];
    __block BOOL ok = NO;
    wd_run_on_main_sync(^{
        @autoreleasepool {
            NSPasteboard *pb = [NSPasteboard generalPasteboard];
            [pb clearContents];
            ok = [pb setData:d forType:NSPasteboardTypePNG];
        }
    });
    return ok ? 0 : -1;
}

// ---- Power / Display Wake ----

static IOPMAssertionID g_awakeAssertID = 0;
static BOOL            g_awakeActive = NO;

void wd_mac_wake_display(void) {
    IOPMAssertionID aid = 0;
    IOPMAssertionDeclareUserActivity(CFSTR("WhiteDesk Remote Session"), kIOPMUserActiveLocal, &aid);
}

void wd_mac_keep_awake(int active) {
    if (active && !g_awakeActive) {
        if (IOPMAssertionCreateWithName(kIOPMAssertionTypePreventUserIdleDisplaySleep,
                                        kIOPMAssertionLevelOn,
                                        CFSTR("WhiteDesk Remote Control Active"),
                                        &g_awakeAssertID) == kIOReturnSuccess) {
            g_awakeActive = YES;
        }
    } else if (!active && g_awakeActive) {
        IOPMAssertionRelease(g_awakeAssertID);
        g_awakeAssertID = 0;
        g_awakeActive = NO;
    }
}

char *wd_mac_window_owner_at_point(double gx, double gy) {
    @autoreleasepool {
        CGPoint pt = CGPointMake(gx, gy);
        CFArrayRef list = CGWindowListCopyWindowInfo(
            kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements,
            kCGNullWindowID);
        if (!list) {
            return strdup("");
        }
        CFIndex count = CFArrayGetCount(list);
        NSString *hitOwner = nil;
        for (CFIndex i = 0; i < count; i++) {
            NSDictionary *info = (__bridge NSDictionary *)CFArrayGetValueAtIndex(list, i);
            if (!info) continue;
            NSNumber *layerNum = info[(__bridge NSString *)kCGWindowLayer];
            if (!layerNum || layerNum.intValue != 0) continue; // normal app windows only
            NSNumber *alphaNum = info[(__bridge NSString *)kCGWindowAlpha];
            if (alphaNum && alphaNum.doubleValue <= 0.01) continue;
            NSDictionary *bDict = info[(__bridge NSString *)kCGWindowBounds];
            if (!bDict) continue;
            CGRect bounds = CGRectZero;
            if (!CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)bDict, &bounds)) continue;
            if (bounds.size.width < 32 || bounds.size.height < 32) continue;
            if (CGRectContainsPoint(bounds, pt)) {
                hitOwner = info[(__bridge NSString *)kCGWindowOwnerName] ?: @"";
                break;
            }
        }
        CFRelease(list);
        if (!hitOwner) {
            return strdup("__DESKTOP__");
        }
        return strdup(hitOwner.UTF8String ?: "");
    }
}
