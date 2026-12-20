//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <QuartzCore/QuartzCore.h>
#include <stdlib.h>
#include <string.h>
#include "cocoa_bridge.h"

extern void wd_viewer_install_event_monitor(void);
extern NSMenu *wd_viewer_build_control_menu(void);

static NSImage *wd_image_from_bgra(const uint8_t *bgra, int px, NSSize logicalSize) {
    if (!bgra || px <= 0) return nil;
    // Convert unpremultiplied BGRA -> premultiplied RGBA for NSBitmapImageRep
    NSBitmapImageRep *rep = [[NSBitmapImageRep alloc]
        initWithBitmapDataPlanes:NULL
                      pixelsWide:px
                      pixelsHigh:px
                   bitsPerSample:8
                 samplesPerPixel:4
                        hasAlpha:YES
                        isPlanar:NO
                  colorSpaceName:NSDeviceRGBColorSpace
                     bytesPerRow:px * 4
                    bitsPerPixel:32];
    if (!rep) return nil;
    uint8_t *dst = [rep bitmapData];
    int total = px * px;
    for (int i = 0; i < total; i++) {
        uint32_t b = bgra[i * 4 + 0];
        uint32_t g = bgra[i * 4 + 1];
        uint32_t r = bgra[i * 4 + 2];
        uint32_t a = bgra[i * 4 + 3];
        dst[i * 4 + 0] = (uint8_t)((r * a + 127) / 255);
        dst[i * 4 + 1] = (uint8_t)((g * a + 127) / 255);
        dst[i * 4 + 2] = (uint8_t)((b * a + 127) / 255);
        dst[i * 4 + 3] = (uint8_t)a;
    }
    NSImage *img = [[NSImage alloc] initWithSize:logicalSize];
    [img addRepresentation:rep];
    return img;
}

@class WDLauncherController;

@interface WDCanvasView : NSView {
@public
    NSMutableData *_pixBuf;
    BOOL           _handCursor;
}
@property (nonatomic, weak) WDLauncherController *controller;
@end

@interface WDLauncherController : NSObject <NSApplicationDelegate, NSWindowDelegate, NSTextFieldDelegate>
@property (nonatomic, strong) NSWindow          *window;
@property (nonatomic, strong) WDCanvasView      *canvasView;
@property (nonatomic, strong) NSStatusItem      *statusItem;
@property (nonatomic, strong) NSMenuItem        *trayStatusItem;
@property (nonatomic, strong) NSMenuItem        *trayHostToggleItem;
@property (nonatomic, strong) NSMenuItem        *trayAutoToggleItem;
@property (nonatomic, strong) NSMenuItem        *appAutoUpdateItem;
@property (nonatomic, strong) NSMenuItem        *appSuppressUpdateItem;
@property (nonatomic, strong) NSMenuItem        *trayAutoUpdateItem;
@property (nonatomic, strong) NSMenuItem        *traySuppressUpdateItem;

@property (nonatomic, strong) NSWindow            *progWindow;
@property (nonatomic, strong) NSTextField         *progLabel;
@property (nonatomic, strong) NSProgressIndicator *progBar;
@property (nonatomic, strong) NSButton            *progCancelBtn;

@property (nonatomic, strong) NSTextField       *pwField;
@property (nonatomic, strong) NSTextField       *addrInput;
@property (nonatomic, strong) NSSecureTextField *connPwInput;

@property (nonatomic, strong) NSImage           *brandIcon;
@property (nonatomic, strong) NSImage           *trayIcon;
@property (nonatomic, assign) BOOL               startInTray;
@property (nonatomic, assign) BOOL               quitting;
@property (nonatomic, assign) BOOL               suppressFieldEvents;
@end

static WDLauncherController *g_launcher = nil;
static int g_cached_auto_check = 1;
static int g_cached_suppress_prompt = 0;
static int g_init_lx = 0;
static int g_init_ly = 0;
static int g_has_init_lpos = 0;

@implementation WDCanvasView

- (BOOL)isFlipped { return YES; }
- (BOOL)acceptsFirstResponder { return YES; }

- (void)updateTrackingAreas {
    [super updateTrackingAreas];
    for (NSTrackingArea *ta in [self.trackingAreas copy]) {
        [self removeTrackingArea:ta];
    }
    NSTrackingAreaOptions opts = NSTrackingMouseMoved | NSTrackingMouseEnteredAndExited |
                                 NSTrackingActiveAlways | NSTrackingInVisibleRect | NSTrackingCursorUpdate;
    NSTrackingArea *ta = [[NSTrackingArea alloc] initWithRect:NSZeroRect options:opts owner:self userInfo:nil];
    [self addTrackingArea:ta];
}

- (int)activeFocusedField {
    WDLauncherController *c = self.controller;
    if (!c || !self.window) return 0;
    NSResponder *fr = self.window.firstResponder;
    if ([fr isKindOfClass:[NSTextView class]]) {
        id dlg = [(NSTextView *)fr delegate];
        if (dlg == c.pwField)     return 1;
        if (dlg == c.addrInput)   return 2;
        if (dlg == c.connPwInput) return 3;
    }
    return 0;
}

- (void)drawRect:(NSRect)dirtyRect {
    CGFloat scale = self.window ? self.window.backingScaleFactor : 2.0;
    if (scale < 1.0) scale = 2.0;
    int lw = (int)self.bounds.size.width;
    int lh = (int)self.bounds.size.height;
    if (lw <= 0 || lh <= 0) return;

    int pw = (int)(lw * scale);
    int ph = (int)(lh * scale);
    NSUInteger need = (NSUInteger)(pw * ph * 4);
    if (!_pixBuf || _pixBuf.length < need) {
        _pixBuf = [NSMutableData dataWithLength:need];
    }
    int foc = [self activeFocusedField];
    goLauncherPaint(pw, ph, (double)scale, foc, (uint8_t *)_pixBuf.mutableBytes);
}

- (void)cursorUpdate:(NSEvent *)event {
    if (_handCursor) [[NSCursor pointingHandCursor] set];
    else [[NSCursor arrowCursor] set];
}

- (void)mouseMoved:(NSEvent *)event {
    NSPoint p = [self convertPoint:event.locationInWindow fromView:nil];
    int hit = goLauncherMouseMove((int)p.x, (int)p.y);
    BOOL wantHand = (hit != 0);
    if (wantHand != _handCursor) {
        _handCursor = wantHand;
        if (_handCursor) [[NSCursor pointingHandCursor] set];
        else [[NSCursor arrowCursor] set];
    }
}

- (void)mouseExited:(NSEvent *)event {
    if (_handCursor) {
        _handCursor = NO;
        [[NSCursor arrowCursor] set];
    }
    goLauncherMouseLeave();
}

- (void)mouseDown:(NSEvent *)event {
    [self.window makeFirstResponder:self];
    [self setNeedsDisplay:YES];
    NSPoint p = [self convertPoint:event.locationInWindow fromView:nil];
    if (event.modifierFlags & NSEventModifierFlagControl) {
        goLauncherRightClick((int)p.x, (int)p.y);
        return;
    }
    goLauncherMouseDown((int)p.x, (int)p.y);
}

- (void)rightMouseDown:(NSEvent *)event {
    [self.window makeFirstResponder:self];
    NSPoint p = [self convertPoint:event.locationInWindow fromView:nil];
    goLauncherRightClick((int)p.x, (int)p.y);
}

- (void)mouseUp:(NSEvent *)event {
    NSPoint p = [self convertPoint:event.locationInWindow fromView:nil];
    goLauncherMouseUp((int)p.x, (int)p.y);
}

- (void)scrollWheel:(NSEvent *)event {
    double dy = event.scrollingDeltaY;
    if (fabs(dy) < 0.5) return;
    goLauncherScroll(dy > 0 ? 120 : -120);
}

@end

// ---- Canvas Drawing Primitives Invoked Synchronously from Go during -drawRect: ----

void wd_canvas_blit_bgra(const uint8_t *bgra, int phys_w, int phys_h, double logical_w, double logical_h) {
    if (!bgra || phys_w <= 0 || phys_h <= 0) return;
    CGContextRef ctx = [[NSGraphicsContext currentContext] CGContext];
    if (!ctx) return;

    CGColorSpaceRef cs = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
    CGDataProviderRef dp = CGDataProviderCreateWithData(NULL, bgra, (size_t)phys_w * (size_t)phys_h * 4, NULL);
    CGBitmapInfo bi = kCGBitmapByteOrder32Little | kCGImageAlphaNoneSkipFirst;
    CGImageRef img = CGImageCreate((size_t)phys_w, (size_t)phys_h, 8, 32, (size_t)phys_w * 4,
                                   cs, bi, dp, NULL, false, kCGRenderingIntentDefault);
    if (img) {
        CGContextSaveGState(ctx);
        // In a flipped NSView, CoreGraphics CGContextDrawImage draws upside-down unless flipped back locally.
        CGContextTranslateCTM(ctx, 0, logical_h);
        CGContextScaleCTM(ctx, 1.0, -1.0);
        CGContextDrawImage(ctx, CGRectMake(0, 0, logical_w, logical_h), img);
        CGContextRestoreGState(ctx);
        CGImageRelease(img);
    }
    CGDataProviderRelease(dp);
    CGColorSpaceRelease(cs);
}

static NSFont *wd_font_for_kind(int kind) {
    switch (kind) {
    case WDFontTitle:    return [NSFont systemFontOfSize:20.0 weight:NSFontWeightBold];
    case WDFontSection:  return [NSFont systemFontOfSize:12.0 weight:NSFontWeightSemibold];
    case WDFontBody:     return [NSFont systemFontOfSize:12.5 weight:NSFontWeightRegular];
    case WDFontBodyBold: return [NSFont systemFontOfSize:13.0 weight:NSFontWeightSemibold];
    case WDFontCaption:  return [NSFont systemFontOfSize:11.0 weight:NSFontWeightRegular];
    case WDFontMono:     return [NSFont monospacedSystemFontOfSize:12.5 weight:NSFontWeightMedium];
    default:             return [NSFont systemFontOfSize:12.5 weight:NSFontWeightRegular];
    }
}

void wd_canvas_draw_text(const char *text, double x, double y, double w, double h,
                         int font_kind, uint8_t r, uint8_t g, uint8_t b, int align) {
    if (!text || w <= 0 || h <= 0) return;
    NSString *str = [NSString stringWithUTF8String:text];
    if (!str || str.length == 0) return;

    NSFont *font = wd_font_for_kind(font_kind);
    NSColor *col = [NSColor colorWithSRGBRed:r / 255.0 green:g / 255.0 blue:b / 255.0 alpha:1.0];
    NSMutableParagraphStyle *ps = [[NSMutableParagraphStyle alloc] init];
    ps.lineBreakMode = NSLineBreakByTruncatingTail;
    if (align == WDAlignCenter)     ps.alignment = NSTextAlignmentCenter;
    else if (align == WDAlignRight) ps.alignment = NSTextAlignmentRight;
    else                            ps.alignment = NSTextAlignmentLeft;

    NSDictionary *attrs = @{
        NSFontAttributeName: font,
        NSForegroundColorAttributeName: col,
        NSParagraphStyleAttributeName: ps,
    };
    NSSize sz = [str sizeWithAttributes:attrs];
    CGFloat ty = y + (h - sz.height) * 0.5;
    [str drawInRect:NSMakeRect(x, ty, w, sz.height + 2.0) withAttributes:attrs];
}

// ---- Launcher Controller ----

static void wd_style_borderless_field(NSTextField *tf, NSFont *font, NSString *placeholder) {
    tf.bordered = NO;
    tf.bezeled = NO;
    tf.drawsBackground = NO;
    tf.focusRingType = NSFocusRingTypeNone;
    tf.font = font;
    tf.textColor = [NSColor colorWithSRGBRed:0.114 green:0.114 blue:0.122 alpha:1.0];
    tf.lineBreakMode = NSLineBreakByClipping;
    if (tf.cell) {
        tf.cell.scrollable = YES;
        tf.cell.wraps = NO;
    }
    if (placeholder) {
        NSDictionary *pAttrs = @{
            NSForegroundColorAttributeName: [NSColor colorWithSRGBRed:0.62 green:0.62 blue:0.66 alpha:1.0],
            NSFontAttributeName: font,
        };
        tf.placeholderAttributedString = [[NSAttributedString alloc] initWithString:placeholder attributes:pAttrs];
    }
}

@implementation WDLauncherController

- (void)applyUnifiedIcons {
    NSImage *bundleIcon = nil;
    NSString *icnsPath = [[NSBundle mainBundle] pathForResource:@"AppIcon" ofType:@"icns"];
    if (icnsPath) {
        bundleIcon = [[NSImage alloc] initWithContentsOfFile:icnsPath];
    }
    if (bundleIcon) {
        [NSApp setApplicationIconImage:bundleIcon];
    } else if (self.brandIcon) {
        [NSApp setApplicationIconImage:self.brandIcon];
    }
}

- (void)setupMainMenu {
    NSMenu *menubar = [[NSMenu alloc] init];

    NSMenuItem *appRoot = [[NSMenuItem alloc] init];
    [menubar addItem:appRoot];
    NSMenu *appMenu = [[NSMenu alloc] initWithTitle:@"WhiteDesk"];
    [appMenu addItemWithTitle:@"打开 WhiteDesk 主界面" action:@selector(onShowMainWindow:) keyEquivalent:@"0"];
    [appMenu addItem:[NSMenuItem separatorItem]];
    NSMenuItem *appCheckUpd = [[NSMenuItem alloc] initWithTitle:@"检查更新…" action:@selector(onCheckUpdates:) keyEquivalent:@""];
    appCheckUpd.target = self;
    [appMenu addItem:appCheckUpd];
    self.appAutoUpdateItem = [[NSMenuItem alloc] initWithTitle:@"启动时自动检查更新" action:@selector(onToggleAutoCheckUpdate:) keyEquivalent:@""];
    self.appAutoUpdateItem.target = self;
    self.appAutoUpdateItem.state = g_cached_auto_check ? NSControlStateValueOn : NSControlStateValueOff;
    [appMenu addItem:self.appAutoUpdateItem];
    self.appSuppressUpdateItem = [[NSMenuItem alloc] initWithTitle:@"不提示更新" action:@selector(onToggleSuppressUpdatePrompt:) keyEquivalent:@""];
    self.appSuppressUpdateItem.target = self;
    self.appSuppressUpdateItem.state = g_cached_suppress_prompt ? NSControlStateValueOn : NSControlStateValueOff;
    [appMenu addItem:self.appSuppressUpdateItem];
    [appMenu addItem:[NSMenuItem separatorItem]];
    [appMenu addItemWithTitle:@"隐藏窗口到状态栏" action:@selector(onHideToTray:) keyEquivalent:@"w"];
    [appMenu addItem:[NSMenuItem separatorItem]];
    NSMenuItem *quitItem = [[NSMenuItem alloc] initWithTitle:@"彻底退出 WhiteDesk"
                                                      action:@selector(onQuitClicked:)
                                               keyEquivalent:@"q"];
    quitItem.keyEquivalentModifierMask = NSEventModifierFlagCommand | NSEventModifierFlagOption;
    [appMenu addItem:quitItem];
    [appRoot setSubmenu:appMenu];

    NSMenuItem *editRoot = [[NSMenuItem alloc] init];
    [menubar addItem:editRoot];
    NSMenu *editMenu = [[NSMenu alloc] initWithTitle:@"编辑"];
    [editMenu addItemWithTitle:@"撤销" action:@selector(undo:) keyEquivalent:@"z"];
    [editMenu addItem:[NSMenuItem separatorItem]];
    [editMenu addItemWithTitle:@"剪切" action:@selector(cut:) keyEquivalent:@"x"];
    [editMenu addItemWithTitle:@"复制" action:@selector(copy:) keyEquivalent:@"c"];
    [editMenu addItemWithTitle:@"粘贴" action:@selector(paste:) keyEquivalent:@"v"];
    [editMenu addItemWithTitle:@"全选" action:@selector(selectAll:) keyEquivalent:@"a"];
    [editRoot setSubmenu:editMenu];

    NSMenuItem *ctrlRoot = [[NSMenuItem alloc] init];
    [menubar addItem:ctrlRoot];
    [ctrlRoot setSubmenu:wd_viewer_build_control_menu()];

    [NSApp setMainMenu:menubar];
}

- (void)setupStatusBar {
    self.statusItem = [[NSStatusBar systemStatusBar] statusItemWithLength:NSVariableStatusItemLength];
    NSStatusBarButton *btn = self.statusItem.button;
    if (btn) {
        if (self.trayIcon) {
            [self.trayIcon setTemplate:NO];
            btn.image = self.trayIcon;
        } else {
            btn.title = @"WD";
        }
        btn.toolTip = @"WhiteDesk — 局域网远程桌面";
    }
    NSMenu *m = [[NSMenu alloc] initWithTitle:@"WhiteDesk"];

    NSMenuItem *openItem = [[NSMenuItem alloc] initWithTitle:@"打开 WhiteDesk 主界面" action:@selector(onShowMainWindow:) keyEquivalent:@""];
    openItem.target = self;
    [m addItem:openItem];

    self.trayStatusItem = [[NSMenuItem alloc] initWithTitle:@"状态：准备中…" action:nil keyEquivalent:@""];
    self.trayStatusItem.enabled = NO;
    [m addItem:self.trayStatusItem];

    [m addItem:[NSMenuItem separatorItem]];

    self.trayHostToggleItem = [[NSMenuItem alloc] initWithTitle:@"允许远程控制本机" action:@selector(onTrayToggleHost:) keyEquivalent:@""];
    self.trayHostToggleItem.target = self;
    [m addItem:self.trayHostToggleItem];

    self.trayAutoToggleItem = [[NSMenuItem alloc] initWithTitle:@"开机自动启动后台常驻" action:@selector(onTrayToggleAuto:) keyEquivalent:@""];
    self.trayAutoToggleItem.target = self;
    [m addItem:self.trayAutoToggleItem];

    NSMenuItem *inboxItem = [[NSMenuItem alloc] initWithTitle:@"打开默认接收文件夹" action:@selector(onTrayOpenInbox:) keyEquivalent:@""];
    inboxItem.target = self;
    [m addItem:inboxItem];

    [m addItem:[NSMenuItem separatorItem]];

    NSMenuItem *trayCheckUpd = [[NSMenuItem alloc] initWithTitle:@"检查更新…" action:@selector(onCheckUpdates:) keyEquivalent:@""];
    trayCheckUpd.target = self;
    [m addItem:trayCheckUpd];

    self.trayAutoUpdateItem = [[NSMenuItem alloc] initWithTitle:@"启动时自动检查更新" action:@selector(onToggleAutoCheckUpdate:) keyEquivalent:@""];
    self.trayAutoUpdateItem.target = self;
    self.trayAutoUpdateItem.state = g_cached_auto_check ? NSControlStateValueOn : NSControlStateValueOff;
    [m addItem:self.trayAutoUpdateItem];

    self.traySuppressUpdateItem = [[NSMenuItem alloc] initWithTitle:@"不提示更新" action:@selector(onToggleSuppressUpdatePrompt:) keyEquivalent:@""];
    self.traySuppressUpdateItem.target = self;
    self.traySuppressUpdateItem.state = g_cached_suppress_prompt ? NSControlStateValueOn : NSControlStateValueOff;
    [m addItem:self.traySuppressUpdateItem];

    [m addItem:[NSMenuItem separatorItem]];
    NSMenuItem *quitItem = [[NSMenuItem alloc] initWithTitle:@"彻底退出 WhiteDesk" action:@selector(onQuitClicked:) keyEquivalent:@""];
    quitItem.target = self;
    [m addItem:quitItem];

    self.statusItem.menu = m;
}

- (void)buildLauncherWindow {
    // Exact 600x656 logical content layout matching Windows internal/ui/launcher.go!
    NSRect rect = NSMakeRect(0, 0, 600, 656);
    NSWindowStyleMask style = NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskMiniaturizable;
    self.window = [[NSWindow alloc] initWithContentRect:rect styleMask:style backing:NSBackingStoreBuffered defer:NO];
    self.window.title = @"WhiteDesk";
    self.window.delegate = self;
    self.window.releasedWhenClosed = NO;
    self.window.backgroundColor = [NSColor colorWithSRGBRed:0.949 green:0.949 blue:0.969 alpha:1.0];
    if (g_has_init_lpos) {
        NSRect wf = self.window.frame;
        wf.origin = NSMakePoint((CGFloat)g_init_lx, (CGFloat)g_init_ly);
        NSScreen *best = [NSScreen mainScreen];
        CGFloat bestArea = -1.0;
        for (NSScreen *s in [NSScreen screens]) {
            NSRect inter = NSIntersectionRect(wf, s.visibleFrame);
            CGFloat area = inter.size.width * inter.size.height;
            if (inter.size.width >= 100 && inter.size.height >= 80 && area > bestArea) {
                bestArea = area;
                best = s;
            }
        }
        if (best && bestArea > 0) {
            NSRect vis = best.visibleFrame;
            if (wf.origin.x < vis.origin.x) wf.origin.x = vis.origin.x;
            if (wf.origin.x + wf.size.width > NSMaxX(vis)) wf.origin.x = NSMaxX(vis) - wf.size.width;
            if (wf.origin.y < vis.origin.y) wf.origin.y = vis.origin.y;
            if (wf.origin.y + wf.size.height > NSMaxY(vis)) wf.origin.y = NSMaxY(vis) - wf.size.height;
            [self.window setFrameOrigin:wf.origin];
        } else {
            [self.window center];
        }
    } else {
        [self.window center];
    }

    self.canvasView = [[WDCanvasView alloc] initWithFrame:rect];
    self.canvasView.controller = self;
    self.window.contentView = self.canvasView;

    // 1. Host Password input inside pill (342, 149, 142, 30)
    self.pwField = [[NSTextField alloc] initWithFrame:NSMakeRect(351, 155, 124, 19)];
    wd_style_borderless_field(self.pwField, [NSFont monospacedSystemFontOfSize:13.0 weight:NSFontWeightMedium], @"访问密码");
    self.pwField.delegate = self;
    [self.canvasView addSubview:self.pwField];

    // 2. Remote Address input inside pill (34, 472, 216, 36)
    self.addrInput = [[NSTextField alloc] initWithFrame:NSMakeRect(45, 481, 194, 19)];
    wd_style_borderless_field(self.addrInput, [NSFont systemFontOfSize:12.5 weight:NSFontWeightRegular], @"输入对方 IP（如 192.168.1.20）");
    self.addrInput.delegate = self;
    self.addrInput.target = self;
    self.addrInput.action = @selector(onInputEnter:);
    [self.canvasView addSubview:self.addrInput];

    // 3. Remote Password input inside pill (260, 472, 166, 36)
    self.connPwInput = [[NSSecureTextField alloc] initWithFrame:NSMakeRect(271, 481, 144, 19)];
    wd_style_borderless_field(self.connPwInput, [NSFont systemFontOfSize:12.5 weight:NSFontWeightRegular], @"访问密码");
    self.connPwInput.delegate = self;
    self.connPwInput.target = self;
    self.connPwInput.action = @selector(onInputEnter:);
    [self.canvasView addSubview:self.connPwInput];

    self.pwField.nextKeyView = self.addrInput;
    self.addrInput.nextKeyView = self.connPwInput;
    self.connPwInput.nextKeyView = self.pwField;
}

- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    [self applyUnifiedIcons];
    [self setupMainMenu];
    [self setupStatusBar];
    [self buildLauncherWindow];
    wd_viewer_install_event_monitor();

    [[NSDistributedNotificationCenter defaultCenter]
        addObserver:self
           selector:@selector(onWakeupNotification:)
               name:@"com.whitedesk.app.showMainWindow"
             object:nil];

    if (!self.startInTray) {
        [NSApp activateIgnoringOtherApps:YES];
        [self.window makeKeyAndOrderFront:nil];
        [self.window makeFirstResponder:self.canvasView];
    }
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)sender hasVisibleWindows:(BOOL)flag {
    [self onShowMainWindow:nil];
    return YES;
}

- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)sender {
    if (self.window && !self.window.miniaturized) {
        NSRect f = self.window.frame;
        goLauncherOnWindowMoved((int)f.origin.x, (int)f.origin.y);
    }
    self.quitting = YES;
    goLauncherOnQuitApp();
    return NSTerminateNow;
}

- (void)windowDidMove:(NSNotification *)notification {
    if (notification.object == self.window && self.window.isVisible && !self.window.miniaturized) {
        NSRect f = self.window.frame;
        goLauncherOnWindowMoved((int)f.origin.x, (int)f.origin.y);
    }
}

- (void)windowDidBecomeKey:(NSNotification *)notification {
    if (notification.object == self.window) {
        goLauncherOnTrayAction(4);
    }
}

- (BOOL)windowShouldClose:(NSWindow *)sender {
    if (sender == self.progWindow) {
        if (self.progCancelBtn) self.progCancelBtn.enabled = NO;
        if (self.progLabel) self.progLabel.stringValue = @"正在取消更新…";
        goLauncherCancelUpdate();
        return NO;
    }
    if (sender == self.window && !self.quitting) {
        NSRect f = self.window.frame;
        goLauncherOnWindowMoved((int)f.origin.x, (int)f.origin.y);
        [self.window orderOut:nil];
        return NO;
    }
    return YES;
}

// ---- Text Field Focus & Live Edit Notifications ----

- (void)controlTextDidBeginEditing:(NSNotification *)obj {
    [self.canvasView setNeedsDisplay:YES];
}

- (void)controlTextDidEndEditing:(NSNotification *)obj {
    [self.canvasView setNeedsDisplay:YES];
}

- (void)controlTextDidChange:(NSNotification *)obj {
    [self.canvasView setNeedsDisplay:YES];
    if (self.suppressFieldEvents) return;
    if (obj.object == self.pwField) {
        char *s = strdup(self.pwField.stringValue.UTF8String ?: "");
        goLauncherOnPwChanged(s);
        free(s);
    } else if (obj.object == self.addrInput) {
        char *s = strdup(self.addrInput.stringValue.UTF8String ?: "");
        goLauncherOnAddrChanged(s);
        free(s);
    } else if (obj.object == self.connPwInput) {
        goLauncherOnConnPwManualEdit();
    }
}

- (void)onInputEnter:(id)sender {
    char *a = strdup(self.addrInput.stringValue.UTF8String ?: "");
    char *p = strdup(self.connPwInput.stringValue.UTF8String ?: "");
    goLauncherOnSubmitConnect(a, p);
    free(a);
    free(p);
}

// ---- Menu & Tray Actions ----

- (void)onWakeupNotification:(NSNotification *)note {
    [self onShowMainWindow:nil];
}

- (void)onShowMainWindow:(id)sender {
    [NSApp activateIgnoringOtherApps:YES];
    [self.window makeKeyAndOrderFront:nil];
    [self.canvasView setNeedsDisplay:YES];
}

- (void)onHideToTray:(id)sender {
    [self.window orderOut:nil];
}

- (void)onTrayToggleHost:(id)sender { goLauncherOnTrayAction(1); }
- (void)onTrayToggleAuto:(id)sender { goLauncherOnTrayAction(2); }
- (void)onTrayOpenInbox:(id)sender  { goLauncherOnTrayAction(3); }
- (void)onCheckUpdates:(id)sender               { goLauncherOnTrayAction(5); }
- (void)onToggleAutoCheckUpdate:(id)sender      { goLauncherOnTrayAction(6); }
- (void)onToggleSuppressUpdatePrompt:(id)sender { goLauncherOnTrayAction(7); }

- (void)onCancelUpdateProgress:(id)sender {
    if (self.progCancelBtn) self.progCancelBtn.enabled = NO;
    if (self.progLabel) self.progLabel.stringValue = @"正在取消更新…";
    goLauncherCancelUpdate();
}

- (void)onQuitClicked:(id)sender {
    self.quitting = YES;
    goLauncherOnQuitApp();
    [NSApp terminate:nil];
}

@end

// ---- C Bridge Functions ----

static void wd_main_async(dispatch_block_t blk) {
    if ([NSThread isMainThread]) blk();
    else dispatch_async(dispatch_get_main_queue(), blk);
}

void wd_ui_notify_existing_instance(void) {
    @autoreleasepool {
        [[NSDistributedNotificationCenter defaultCenter]
            postNotificationName:@"com.whitedesk.app.showMainWindow"
                          object:nil
                        userInfo:nil
              deliverImmediately:YES];
        NSArray<NSRunningApplication *> *apps =
            [NSRunningApplication runningApplicationsWithBundleIdentifier:@"com.whitedesk.app"];
        pid_t me = getpid();
        for (NSRunningApplication *app in apps) {
            if (app.processIdentifier != me) {
                [app activateWithOptions:NSApplicationActivateIgnoringOtherApps];
                break;
            }
        }
    }
}

void wd_ui_init_and_run(int start_in_tray, const uint8_t *icon_bgra, int icon_px) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
        g_launcher = [[WDLauncherController alloc] init];
        g_launcher.startInTray = (start_in_tray != 0);
        if (icon_bgra && icon_px > 0) {
            g_launcher.brandIcon = wd_image_from_bgra(icon_bgra, icon_px, NSMakeSize(256, 256));
            g_launcher.trayIcon  = wd_image_from_bgra(icon_bgra, icon_px, NSMakeSize(18, 18));
        }
        [NSApp setDelegate:g_launcher];
        [NSApp run];
    }
}

void wd_ui_invalidate(void) {
    wd_main_async(^{
        if (g_launcher && g_launcher.canvasView) {
            [g_launcher.canvasView setNeedsDisplay:YES];
        }
    });
}

void wd_ui_show_launcher(void) {
    wd_main_async(^{ [g_launcher onShowMainWindow:nil]; });
}

void wd_ui_hide_launcher(void) {
    wd_main_async(^{ [g_launcher onHideToTray:nil]; });
}

void wd_ui_quit(void) {
    wd_main_async(^{
        g_launcher.quitting = YES;
        [NSApp terminate:nil];
    });
}

void wd_ui_set_tray_status(const char *status_text, int host_on, int auto_on) {
    NSString *st = status_text ? [NSString stringWithUTF8String:status_text] : @"WhiteDesk";
    wd_main_async(^{
        if (!g_launcher) return;
        if (g_launcher.trayStatusItem) g_launcher.trayStatusItem.title = st;
        if (g_launcher.trayHostToggleItem) {
            g_launcher.trayHostToggleItem.state = host_on ? NSControlStateValueOn : NSControlStateValueOff;
        }
        if (g_launcher.trayAutoToggleItem) {
            g_launcher.trayAutoToggleItem.state = auto_on ? NSControlStateValueOn : NSControlStateValueOff;
        }
        if (g_launcher.statusItem && g_launcher.statusItem.button) {
            g_launcher.statusItem.button.toolTip = st;
        }
    });
}

void wd_ui_set_update_menu_state(int auto_check, int suppress_prompt) {
    g_cached_auto_check = auto_check ? 1 : 0;
    g_cached_suppress_prompt = suppress_prompt ? 1 : 0;
    NSControlStateValue autoSt = g_cached_auto_check ? NSControlStateValueOn : NSControlStateValueOff;
    NSControlStateValue suppSt = g_cached_suppress_prompt ? NSControlStateValueOn : NSControlStateValueOff;
    wd_main_async(^{
        if (!g_launcher) return;
        if (g_launcher.appAutoUpdateItem)      g_launcher.appAutoUpdateItem.state = autoSt;
        if (g_launcher.trayAutoUpdateItem)     g_launcher.trayAutoUpdateItem.state = autoSt;
        if (g_launcher.appSuppressUpdateItem)  g_launcher.appSuppressUpdateItem.state = suppSt;
        if (g_launcher.traySuppressUpdateItem) g_launcher.traySuppressUpdateItem.state = suppSt;
    });
}

void wd_ui_set_launcher_pos(int x, int y, int has_pos) {
    g_init_lx = x;
    g_init_ly = y;
    g_has_init_lpos = has_pos ? 1 : 0;
}

void wd_ui_set_pw_field(const char *pw) {
    NSString *s = pw ? [NSString stringWithUTF8String:pw] : @"";
    wd_main_async(^{
        if (!g_launcher || !g_launcher.pwField) return;
        g_launcher.suppressFieldEvents = YES;
        g_launcher.pwField.stringValue = s;
        g_launcher.suppressFieldEvents = NO;
        [g_launcher.canvasView setNeedsDisplay:YES];
    });
}

void wd_ui_set_addr_field(const char *addr) {
    NSString *s = addr ? [NSString stringWithUTF8String:addr] : @"";
    wd_main_async(^{
        if (!g_launcher || !g_launcher.addrInput) return;
        g_launcher.suppressFieldEvents = YES;
        g_launcher.addrInput.stringValue = s;
        g_launcher.suppressFieldEvents = NO;
        [g_launcher.canvasView setNeedsDisplay:YES];
    });
}

void wd_ui_set_conn_pw_field(const char *pw) {
    NSString *s = pw ? [NSString stringWithUTF8String:pw] : @"";
    wd_main_async(^{
        if (!g_launcher || !g_launcher.connPwInput) return;
        g_launcher.suppressFieldEvents = YES;
        g_launcher.connPwInput.stringValue = s;
        g_launcher.suppressFieldEvents = NO;
        [g_launcher.canvasView setNeedsDisplay:YES];
    });
}

void wd_ui_get_connect_inputs(char **out_addr, char **out_pw) {
    if (!out_addr || !out_pw) return;
    *out_addr = NULL;
    *out_pw = NULL;
    dispatch_block_t blk = ^{
        if (!g_launcher) return;
        *out_addr = strdup(g_launcher.addrInput.stringValue.UTF8String ?: "");
        *out_pw   = strdup(g_launcher.connPwInput.stringValue.UTF8String ?: "");
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);
}

void wd_ui_alert(const char *title, const char *message, int is_error) {
    NSString *t = title ? [NSString stringWithUTF8String:title] : @"WhiteDesk";
    NSString *m = message ? [NSString stringWithUTF8String:message] : @"";
    wd_main_async(^{
        [NSApp activateIgnoringOtherApps:YES];
        NSAlert *al = [[NSAlert alloc] init];
        al.messageText = t;
        al.informativeText = m;
        al.alertStyle = is_error ? NSAlertStyleCritical : NSAlertStyleInformational;
        [al addButtonWithTitle:@"确定"];
        [al runModal];
    });
}

int wd_ui_confirm(const char *title, const char *message) {
    NSString *t = title ? [NSString stringWithUTF8String:title] : @"WhiteDesk";
    NSString *m = message ? [NSString stringWithUTF8String:message] : @"";
    __block NSModalResponse resp = NSAlertSecondButtonReturn;
    dispatch_block_t blk = ^{
        NSAlert *al = [[NSAlert alloc] init];
        al.messageText = t;
        al.informativeText = m;
        [al addButtonWithTitle:@"传输"];
        [al addButtonWithTitle:@"取消"];
        resp = [al runModal];
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);
    return (resp == NSAlertFirstButtonReturn) ? 1 : 0;
}

int wd_ui_choice(const char *title, const char *message, const char *btn1, const char *btn2) {
    NSString *t  = title   ? [NSString stringWithUTF8String:title]   : @"WhiteDesk";
    NSString *m  = message ? [NSString stringWithUTF8String:message] : @"";
    NSString *b1 = btn1    ? [NSString stringWithUTF8String:btn1]    : @"确定";
    NSString *b2 = btn2    ? [NSString stringWithUTF8String:btn2]    : @"取消";
    __block NSModalResponse resp = NSAlertSecondButtonReturn;
    dispatch_block_t blk = ^{
        [NSApp activateIgnoringOtherApps:YES];
        NSAlert *al = [[NSAlert alloc] init];
        al.messageText = t;
        al.informativeText = m;
        [al addButtonWithTitle:b1];
        [al addButtonWithTitle:b2];
        resp = [al runModal];
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);
    return (resp == NSAlertFirstButtonReturn) ? 1 : 0;
}

int wd_ui_choice3(const char *title, const char *message, const char *btn1, const char *btn2, const char *btn3) {
    NSString *t  = title   ? [NSString stringWithUTF8String:title]   : @"WhiteDesk";
    NSString *m  = message ? [NSString stringWithUTF8String:message] : @"";
    NSString *b1 = btn1    ? [NSString stringWithUTF8String:btn1]    : @"确定";
    NSString *b2 = btn2    ? [NSString stringWithUTF8String:btn2]    : @"取消";
    NSString *b3 = (btn3 && btn3[0]) ? [NSString stringWithUTF8String:btn3] : nil;
    __block int chosen = 3;
    dispatch_block_t blk = ^{
        [NSApp activateIgnoringOtherApps:YES];
        NSAlert *al = [[NSAlert alloc] init];
        al.messageText = t;
        al.informativeText = m;
        [al addButtonWithTitle:b1];
        [al addButtonWithTitle:b2];
        if (b3) {
            [al addButtonWithTitle:b3];
        }
        NSModalResponse resp = [al runModal];
        if (resp == NSAlertFirstButtonReturn) chosen = 1;
        else if (resp == NSAlertSecondButtonReturn) chosen = 2;
        else chosen = 3;
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);
    return chosen;
}

int wd_ui_update_dialog(const char *title, const char *subtitle, const char *notes,
                        const char *primary_btn, const char *secondary_btn,
                        int *io_auto_check, int *io_suppress_prompt) {
    NSString *t  = title    ? [NSString stringWithUTF8String:title]    : @"检查更新";
    NSString *st = subtitle ? [NSString stringWithUTF8String:subtitle] : @"";
    NSString *nt = notes    ? [NSString stringWithUTF8String:notes]    : @"";
    NSString *pb = (primary_btn && primary_btn[0])     ? [NSString stringWithUTF8String:primary_btn]   : nil;
    NSString *sb = (secondary_btn && secondary_btn[0]) ? [NSString stringWithUTF8String:secondary_btn] : @"关闭";
    int initAuto = (io_auto_check && *io_auto_check) ? 1 : 0;
    int initSupp = (io_suppress_prompt && *io_suppress_prompt) ? 1 : 0;

    __block int clickedPrimary = 0;
    __block int outAuto = initAuto;
    __block int outSupp = initSupp;

    dispatch_block_t blk = ^{
        [NSApp activateIgnoringOtherApps:YES];
        NSAlert *al = [[NSAlert alloc] init];
        al.messageText = t;
        al.informativeText = st;
        if (pb) {
            [al addButtonWithTitle:pb];
        }
        [al addButtonWithTitle:sb];

        NSView *box = [[NSView alloc] initWithFrame:NSMakeRect(0, 0, 440, 236)];

        NSTextField *hdr = [NSTextField labelWithString:@"本次更新内容："];
        hdr.frame = NSMakeRect(0, 214, 240, 18);
        hdr.font = [NSFont systemFontOfSize:12.0 weight:NSFontWeightSemibold];
        hdr.textColor = [NSColor labelColor];
        [box addSubview:hdr];

        NSScrollView *scroll = [[NSScrollView alloc] initWithFrame:NSMakeRect(0, 40, 440, 168)];
        scroll.hasVerticalScroller = YES;
        scroll.hasHorizontalScroller = NO;
        scroll.borderType = NSBezelBorder;

        NSSize cs = scroll.contentSize;
        NSTextView *tv = [[NSTextView alloc] initWithFrame:NSMakeRect(0, 0, cs.width, cs.height)];
        tv.minSize = NSMakeSize(0.0, cs.height);
        tv.maxSize = NSMakeSize(CGFLOAT_MAX, CGFLOAT_MAX);
        tv.verticallyResizable = YES;
        tv.horizontallyResizable = NO;
        tv.autoresizingMask = NSViewWidthSizable;
        tv.textContainer.containerSize = NSMakeSize(cs.width, CGFLOAT_MAX);
        tv.textContainer.widthTracksTextView = YES;
        tv.textContainerInset = NSMakeSize(6, 6);
        tv.editable = NO;
        tv.selectable = YES;
        tv.font = [NSFont systemFontOfSize:12.5];
        tv.textColor = [NSColor labelColor];
        tv.backgroundColor = [NSColor textBackgroundColor];
        tv.string = nt;
        scroll.documentView = tv;
        [box addSubview:scroll];

        NSButton *chkAuto = [NSButton checkboxWithTitle:@"启动时自动检查更新" target:nil action:nil];
        chkAuto.frame = NSMakeRect(0, 8, 196, 22);
        chkAuto.state = initAuto ? NSControlStateValueOn : NSControlStateValueOff;
        [box addSubview:chkAuto];

        NSButton *chkSupp = [NSButton checkboxWithTitle:@"不提示更新" target:nil action:nil];
        chkSupp.frame = NSMakeRect(204, 8, 160, 22);
        chkSupp.state = initSupp ? NSControlStateValueOn : NSControlStateValueOff;
        [box addSubview:chkSupp];

        al.accessoryView = box;
        NSModalResponse resp = [al runModal];
        outAuto = (chkAuto.state == NSControlStateValueOn) ? 1 : 0;
        outSupp = (chkSupp.state == NSControlStateValueOn) ? 1 : 0;
        if (pb && resp == NSAlertFirstButtonReturn) {
            clickedPrimary = 1;
        }
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);

    if (io_auto_check) *io_auto_check = outAuto;
    if (io_suppress_prompt) *io_suppress_prompt = outSupp;
    return clickedPrimary;
}

int wd_ui_prompt_text(const char *title, const char *message, const char *initial, char **out_text) {
    if (!out_text) return 0;
    *out_text = NULL;
    NSString *t   = title   ? [NSString stringWithUTF8String:title]   : @"WhiteDesk";
    NSString *m   = message ? [NSString stringWithUTF8String:message] : @"";
    NSString *ini = initial ? [NSString stringWithUTF8String:initial] : @"";
    __block int accepted = 0;
    dispatch_block_t blk = ^{
        [NSApp activateIgnoringOtherApps:YES];
        NSAlert *al = [[NSAlert alloc] init];
        al.messageText = t;
        al.informativeText = m;
        [al addButtonWithTitle:@"保存"];
        [al addButtonWithTitle:@"取消"];

        NSTextField *tf = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 280, 24)];
        tf.stringValue = ini;
        tf.font = [NSFont systemFontOfSize:13.0];
        al.accessoryView = tf;
        [al layout];
        [[al window] makeFirstResponder:tf];

        if ([al runModal] == NSAlertFirstButtonReturn) {
            accepted = 1;
            *out_text = strdup(tf.stringValue.UTF8String ?: "");
        }
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);
    return accepted;
}

@interface WDPopupMenuTarget : NSObject
@property (nonatomic, assign) int chosenID;
- (void)onPick:(NSMenuItem *)sender;
@end

@implementation WDPopupMenuTarget
- (void)onPick:(NSMenuItem *)sender {
    self.chosenID = (int)sender.tag;
}
@end

// items_spec lines: "id\tdisabled(0|1)\tchecked(0|1)\ttitle" or "-" for separator
int wd_ui_popup_menu(const char *items_spec) {
    if (!items_spec) return 0;
    NSString *raw = [NSString stringWithUTF8String:items_spec];
    __block int picked = 0;
    dispatch_block_t blk = ^{
        WDPopupMenuTarget *tgt = [[WDPopupMenuTarget alloc] init];
        NSMenu *menu = [[NSMenu alloc] initWithTitle:@""];
        menu.autoenablesItems = NO;
        NSArray<NSString *> *lines = [raw componentsSeparatedByString:@"\n"];
        for (NSString *ln in lines) {
            if (ln.length == 0) continue;
            if ([ln isEqualToString:@"-"]) {
                [menu addItem:[NSMenuItem separatorItem]];
                continue;
            }
            NSArray<NSString *> *parts = [ln componentsSeparatedByString:@"\t"];
            if (parts.count < 4) continue;
            int itemID   = parts[0].intValue;
            BOOL dis     = parts[1].intValue != 0;
            BOOL chk     = parts[2].intValue != 0;
            NSString *tt = parts[3];
            NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:tt action:@selector(onPick:) keyEquivalent:@""];
            it.tag = itemID;
            it.enabled = !dis;
            it.state = chk ? NSControlStateValueOn : NSControlStateValueOff;
            if (!dis) it.target = tgt;
            [menu addItem:it];
        }
        NSPoint mouseLoc = [NSEvent mouseLocation];
        [menu popUpMenuPositioningItem:nil atLocation:mouseLoc inView:nil];
        picked = tgt.chosenID;
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);
    return picked;
}

void wd_ui_open_folder(const char *path) {
    if (!path) return;
    NSString *p = [NSString stringWithUTF8String:path];
    wd_main_async(^{
        [[NSWorkspace sharedWorkspace] openURL:[NSURL fileURLWithPath:p]];
    });
}

void wd_ui_open_url(const char *url_str) {
    if (!url_str || !url_str[0]) return;
    NSString *raw = [NSString stringWithUTF8String:url_str];
    if (!raw) return;
    wd_main_async(^{
        NSURL *u = [NSURL URLWithString:raw];
        if (u) {
            [[NSWorkspace sharedWorkspace] openURL:u];
        }
    });
}

void wd_ui_progress_open(const char *title, const char *message) {
    NSString *t = title   ? [NSString stringWithUTF8String:title]   : @"正在更新 WhiteDesk";
    NSString *m = message ? [NSString stringWithUTF8String:message] : @"正在准备更新…";
    wd_main_async(^{
        if (!g_launcher) return;
        if (g_launcher.progWindow) {
            g_launcher.progWindow.delegate = nil;
            [g_launcher.progWindow orderOut:nil];
            [g_launcher.progWindow close];
            g_launcher.progWindow = nil;
        }
        NSRect rect = NSMakeRect(0, 0, 388, 126);
        NSWindow *win = [[NSWindow alloc] initWithContentRect:rect
                                                    styleMask:(NSWindowStyleMaskTitled | NSWindowStyleMaskClosable)
                                                      backing:NSBackingStoreBuffered
                                                        defer:NO];
        win.title = t;
        win.delegate = g_launcher;
        win.releasedWhenClosed = NO;
        [win center];

        NSView *cv = win.contentView;
        NSTextField *lbl = [NSTextField labelWithString:m];
        lbl.frame = NSMakeRect(20, 84, 348, 22);
        lbl.font = [NSFont systemFontOfSize:12.5];
        lbl.lineBreakMode = NSLineBreakByTruncatingTail;
        [cv addSubview:lbl];

        NSProgressIndicator *bar = [[NSProgressIndicator alloc] initWithFrame:NSMakeRect(20, 56, 348, 18)];
        bar.style = NSProgressIndicatorStyleBar;
        bar.minValue = 0.0;
        bar.maxValue = 100.0;
        bar.indeterminate = YES;
        [bar startAnimation:nil];
        [cv addSubview:bar];

        NSButton *btn = [NSButton buttonWithTitle:@"取消" target:g_launcher action:@selector(onCancelUpdateProgress:)];
        btn.frame = NSMakeRect(284, 14, 84, 28);
        [cv addSubview:btn];

        g_launcher.progWindow = win;
        g_launcher.progLabel = lbl;
        g_launcher.progBar = bar;
        g_launcher.progCancelBtn = btn;

        [NSApp activateIgnoringOtherApps:YES];
        [win makeKeyAndOrderFront:nil];
    });
}

void wd_ui_progress_set(const char *message, int percent) {
    NSString *m = message ? [NSString stringWithUTF8String:message] : nil;
    wd_main_async(^{
        if (!g_launcher || !g_launcher.progWindow) return;
        if (m && g_launcher.progLabel) {
            g_launcher.progLabel.stringValue = m;
        }
        if (g_launcher.progBar) {
            if (percent < 0) {
                g_launcher.progBar.indeterminate = YES;
                [g_launcher.progBar startAnimation:nil];
            } else {
                if (g_launcher.progBar.indeterminate) {
                    [g_launcher.progBar stopAnimation:nil];
                    g_launcher.progBar.indeterminate = NO;
                }
                g_launcher.progBar.doubleValue = (double)percent;
            }
        }
    });
}

void wd_ui_progress_close(void) {
    wd_main_async(^{
        if (!g_launcher || !g_launcher.progWindow) return;
        if (g_launcher.progBar) {
            [g_launcher.progBar stopAnimation:nil];
        }
        g_launcher.progWindow.delegate = nil;
        [g_launcher.progWindow orderOut:nil];
        [g_launcher.progWindow close];
        g_launcher.progWindow = nil;
        g_launcher.progLabel = nil;
        g_launcher.progBar = nil;
        g_launcher.progCancelBtn = nil;
    });
}
