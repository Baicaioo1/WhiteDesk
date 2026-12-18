//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <QuartzCore/QuartzCore.h>
#import <IOKit/hidsystem/IOLLEvent.h>
#include <stdlib.h>
#include <string.h>
#include "cocoa_bridge.h"

// Menu actions sent to goViewerOnMenuAction(viewer_id, action, param)
enum {
    WDMenuActionMonitor      = 1,
    WDMenuActionMode         = 2,
    WDMenuActionFPS          = 3,
    WDMenuActionCmdMode      = 4,
    WDMenuActionFullscreen   = 5,
    WDMenuActionSendWinKey   = 6,
    WDMenuActionResetMods    = 7,
    WDMenuActionOpenInbox    = 8,
};

@class WDViewerWindow;

@interface WDViewerView : NSView {
@public
    int     _viewerID;
    CALayer *_videoLayer;
    int     _cursorID;
    double  _wheelAccY;
    double  _wheelAccX;
}
@end

@interface WDViewerWindow : NSWindow <NSWindowDelegate>
@property (nonatomic, assign) int           viewerID;
@property (nonatomic, strong) WDViewerView *remoteView;
@property (nonatomic, assign) int           curMode;
@property (nonatomic, assign) int           curFPS;
@property (nonatomic, assign) int           curCmdMode;
@property (nonatomic, strong) NSArray<NSString *> *monitorTitles;
@property (nonatomic, assign) int           curMonitor;
@end

static NSMutableDictionary<NSNumber *, WDViewerWindow *> *g_viewers = nil;
static NSMenu     *g_ctrlMenu = nil;
static NSMenu     *g_monSubmenu = nil;
static NSMenuItem *g_modeItems[5];
static NSMenuItem *g_fpsItems[3];
static NSMenuItem *g_cmdItems[3];

static WDViewerWindow *wd_active_viewer(void) {
    NSWindow *kw = [NSApp keyWindow];
    if ([kw isKindOfClass:[WDViewerWindow class]]) {
        return (WDViewerWindow *)kw;
    }
    NSWindow *mw = [NSApp mainWindow];
    if ([mw isKindOfClass:[WDViewerWindow class]]) {
        return (WDViewerWindow *)mw;
    }
    return nil;
}

static void wd_refresh_menu_for_viewer(WDViewerWindow *vw) {
    if (!g_ctrlMenu || !vw) return;
    for (int i = 0; i < 5; i++) {
        if (g_modeItems[i]) g_modeItems[i].state = (vw.curMode == i) ? NSControlStateValueOn : NSControlStateValueOff;
    }
    int fpsBucket = (vw.curFPS <= 30) ? 0 : ((vw.curFPS <= 60) ? 1 : 2);
    for (int i = 0; i < 3; i++) {
        if (g_fpsItems[i]) g_fpsItems[i].state = (fpsBucket == i) ? NSControlStateValueOn : NSControlStateValueOff;
    }
    for (int i = 0; i < 3; i++) {
        if (g_cmdItems[i]) g_cmdItems[i].state = (vw.curCmdMode == i) ? NSControlStateValueOn : NSControlStateValueOff;
    }
    if (g_monSubmenu) {
        [g_monSubmenu removeAllItems];
        if (vw.monitorTitles.count == 0) {
            NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:@"默认显示器" action:nil keyEquivalent:@""];
            it.enabled = NO;
            [g_monSubmenu addItem:it];
        } else {
            for (NSUInteger i = 0; i < vw.monitorTitles.count; i++) {
                NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:vw.monitorTitles[i]
                                                            action:@selector(onMenuMonitor:)
                                                     keyEquivalent:@""];
                it.tag = (NSInteger)i;
                it.target = vw;
                it.state = ((int)i == vw.curMonitor) ? NSControlStateValueOn : NSControlStateValueOff;
                [g_monSubmenu addItem:it];
            }
        }
    }
}

@implementation WDViewerView

- (instancetype)initWithFrame:(NSRect)frameRect viewerID:(int)vid {
    if ((self = [super initWithFrame:frameRect])) {
        _viewerID = vid;
        _cursorID = 1;
        self.wantsLayer = YES;
        self.layer.backgroundColor = [NSColor blackColor].CGColor;

        _videoLayer = [CALayer layer];
        _videoLayer.frame = self.bounds;
        _videoLayer.contentsGravity = kCAGravityResizeAspect;
        _videoLayer.backgroundColor = [NSColor blackColor].CGColor;
        _videoLayer.magnificationFilter = kCAFilterLinear;
        _videoLayer.minificationFilter = kCAFilterTrilinear;
        // Disable CoreAnimation's default 0.25s cross-fade on frame updates!
        _videoLayer.actions = @{
            @"contents": [NSNull null],
            @"bounds":   [NSNull null],
            @"position": [NSNull null],
        };
        [self.layer addSublayer:_videoLayer];

        NSTrackingAreaOptions opts = NSTrackingMouseMoved | NSTrackingActiveInKeyWindow |
                                     NSTrackingInVisibleRect | NSTrackingCursorUpdate;
        NSTrackingArea *ta = [[NSTrackingArea alloc] initWithRect:NSZeroRect options:opts owner:self userInfo:nil];
        [self addTrackingArea:ta];

        [self registerForDraggedTypes:@[NSPasteboardTypeFileURL]];
    }
    return self;
}

- (BOOL)isFlipped { return YES; }
- (BOOL)acceptsFirstResponder { return YES; }
- (BOOL)acceptsFirstMouse:(NSEvent *)event { return YES; }

- (void)layout {
    [super layout];
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    _videoLayer.frame = self.bounds;
    [CATransaction commit];
}

- (NSCursor *)currentNSCursor {
    switch (_cursorID) {
    case 0:   // Hidden
    case 255: // Custom cursor drawn in remote video stream -> subtle crosshair/arrow or tiny dot
    {
        static NSCursor *dotCur = nil;
        if (!dotCur) {
            NSImage *img = [[NSImage alloc] initWithSize:NSMakeSize(9, 9)];
            [img lockFocus];
            [[NSColor colorWithWhite:0 alpha:0.85] setFill];
            [[NSBezierPath bezierPathWithOvalInRect:NSMakeRect(2, 2, 5, 5)] fill];
            [[NSColor whiteColor] setFill];
            [[NSBezierPath bezierPathWithOvalInRect:NSMakeRect(3, 3, 3, 3)] fill];
            [img unlockFocus];
            dotCur = [[NSCursor alloc] initWithImage:img hotSpot:NSMakePoint(4, 4)];
        }
        if (_cursorID == 0) {
            static NSCursor *emptyCur = nil;
            if (!emptyCur) {
                NSImage *img = [[NSImage alloc] initWithSize:NSMakeSize(4, 4)];
                emptyCur = [[NSCursor alloc] initWithImage:img hotSpot:NSMakePoint(0, 0)];
            }
            return emptyCur;
        }
        return dotCur;
    }
    case 2:  return [NSCursor IBeamCursor];
    case 4:  return [NSCursor crosshairCursor];
    case 8:  return [NSCursor resizeLeftRightCursor];
    case 9:  return [NSCursor resizeUpDownCursor];
    case 11: return [NSCursor operationNotAllowedCursor];
    case 12: return [NSCursor pointingHandCursor];
    default: return [NSCursor arrowCursor];
    }
}

- (void)cursorUpdate:(NSEvent *)event {
    [[self currentNSCursor] set];
}

- (void)resetCursorRects {
    [super resetCursorRects];
    [self addCursorRect:self.bounds cursor:[self currentNSCursor]];
}

- (void)reportMouse:(NSEvent *)ev button:(int)btn down:(int)down isBtn:(BOOL)isBtn {
    NSPoint p = [self convertPoint:ev.locationInWindow fromView:nil];
    int vw = (int)self.bounds.size.width;
    int vh = (int)self.bounds.size.height;
    if (vw <= 0 || vh <= 0) return;
    if (isBtn) {
        goViewerOnMouseButton(_viewerID, btn, down, (int)p.x, (int)p.y, vw, vh);
    } else {
        goViewerOnMouseMove(_viewerID, (int)p.x, (int)p.y, vw, vh);
    }
}

- (void)mouseMoved:(NSEvent *)ev         { [self reportMouse:ev button:0 down:0 isBtn:NO]; }
- (void)mouseDragged:(NSEvent *)ev       { [self reportMouse:ev button:0 down:0 isBtn:NO]; }
- (void)rightMouseDragged:(NSEvent *)ev  { [self reportMouse:ev button:0 down:0 isBtn:NO]; }
- (void)otherMouseDragged:(NSEvent *)ev  { [self reportMouse:ev button:0 down:0 isBtn:NO]; }

- (void)mouseDown:(NSEvent *)ev          { [self.window makeFirstResponder:self]; [self reportMouse:ev button:0 down:1 isBtn:YES]; }
- (void)mouseUp:(NSEvent *)ev            { [self reportMouse:ev button:0 down:0 isBtn:YES]; }
- (void)rightMouseDown:(NSEvent *)ev     { [self reportMouse:ev button:1 down:1 isBtn:YES]; }
- (void)rightMouseUp:(NSEvent *)ev       { [self reportMouse:ev button:1 down:0 isBtn:YES]; }

- (int)mapOtherBtn:(NSEvent *)ev {
    NSInteger n = ev.buttonNumber;
    if (n == 2) return 2; // Middle
    if (n == 3) return 3; // Back (X1)
    if (n == 4) return 4; // Forward (X2)
    return 2;
}
- (void)otherMouseDown:(NSEvent *)ev     { [self reportMouse:ev button:[self mapOtherBtn:ev] down:1 isBtn:YES]; }
- (void)otherMouseUp:(NSEvent *)ev       { [self reportMouse:ev button:[self mapOtherBtn:ev] down:0 isBtn:YES]; }

- (void)scrollWheel:(NSEvent *)ev {
    if (ev.hasPreciseScrollingDeltas) {
        _wheelAccY += ev.scrollingDeltaY * 3.5;
        _wheelAccX += ev.scrollingDeltaX * 3.5;
        int dy = (int)_wheelAccY;
        int dx = (int)_wheelAccX;
        if (dy != 0) {
            _wheelAccY -= dy;
            goViewerOnWheel(_viewerID, dy, 0);
        }
        if (dx != 0) {
            _wheelAccX -= dx;
            goViewerOnWheel(_viewerID, -dx, 1);
        }
    } else {
        double sy = ev.scrollingDeltaY;
        double sx = ev.scrollingDeltaX;
        if (sy != 0) goViewerOnWheel(_viewerID, (int)(sy * 120.0), 0);
        if (sx != 0) goViewerOnWheel(_viewerID, (int)(-sx * 120.0), 1);
    }
}

// ---- Drag & Drop Files to Remote ----

- (NSDragOperation)draggingEntered:(id<NSDraggingInfo>)sender {
    NSPasteboard *pb = [sender draggingPasteboard];
    if ([pb canReadObjectForClasses:@[[NSURL class]] options:@{NSPasteboardURLReadingFileURLsOnlyKey: @YES}]) {
        return NSDragOperationCopy;
    }
    return NSDragOperationNone;
}

- (NSDragOperation)draggingUpdated:(id<NSDraggingInfo>)sender {
    NSPasteboard *pb = [sender draggingPasteboard];
    if ([pb canReadObjectForClasses:@[[NSURL class]] options:@{NSPasteboardURLReadingFileURLsOnlyKey: @YES}]) {
        return NSDragOperationCopy;
    }
    return NSDragOperationNone;
}

- (BOOL)performDragOperation:(id<NSDraggingInfo>)sender {
    NSPasteboard *pb = [sender draggingPasteboard];
    NSArray<NSURL *> *urls = [pb readObjectsForClasses:@[[NSURL class]]
                                               options:@{NSPasteboardURLReadingFileURLsOnlyKey: @YES}];
    if (urls.count == 0) return NO;
    NSMutableArray<NSString *> *paths = [NSMutableArray arrayWithCapacity:urls.count];
    for (NSURL *u in urls) {
        if (u.isFileURL && u.path.length > 0) [paths addObject:u.path];
    }
    if (paths.count == 0) return NO;

    NSPoint p = [self convertPoint:[sender draggingLocation] fromView:nil];
    int vw = (int)self.bounds.size.width;
    int vh = (int)self.bounds.size.height;
    char *joined = strdup([[paths componentsJoinedByString:@"\n"] UTF8String]);
    goViewerOnDropFiles(_viewerID, joined, (int)p.x, (int)p.y, vw, vh);
    free(joined);
    return YES;
}

@end

@implementation WDViewerWindow

- (void)windowDidBecomeKey:(NSNotification *)notification {
    wd_refresh_menu_for_viewer(self);
    goViewerOnFocus(self.viewerID, 1);
}

- (void)windowDidResignKey:(NSNotification *)notification {
    goViewerOnFocus(self.viewerID, 0);
}

- (void)windowWillClose:(NSNotification *)notification {
    int vid = self.viewerID;
    if (g_viewers) {
        [g_viewers removeObjectForKey:@(vid)];
    }
    goViewerOnClosed(vid);
}

// Menu item handlers
- (void)onMenuMonitor:(NSMenuItem *)sender {
    self.curMonitor = (int)sender.tag;
    wd_refresh_menu_for_viewer(self);
    goViewerOnMenuAction(self.viewerID, WDMenuActionMonitor, (int)sender.tag);
}
- (void)onMenuMode:(NSMenuItem *)sender {
    self.curMode = (int)sender.tag;
    wd_refresh_menu_for_viewer(self);
    goViewerOnMenuAction(self.viewerID, WDMenuActionMode, (int)sender.tag);
}
- (void)onMenuFPS:(NSMenuItem *)sender {
    self.curFPS = (int)sender.tag;
    wd_refresh_menu_for_viewer(self);
    goViewerOnMenuAction(self.viewerID, WDMenuActionFPS, (int)sender.tag);
}
- (void)onMenuCmdMode:(NSMenuItem *)sender {
    self.curCmdMode = (int)sender.tag;
    wd_refresh_menu_for_viewer(self);
    goViewerOnMenuAction(self.viewerID, WDMenuActionCmdMode, (int)sender.tag);
}
- (void)onMenuFullscreen:(id)sender {
    [self toggleFullScreen:nil];
}
- (void)onMenuSendWin:(id)sender {
    goViewerOnMenuAction(self.viewerID, WDMenuActionSendWinKey, 0);
}
- (void)onMenuResetMods:(id)sender {
    goViewerOnMenuAction(self.viewerID, WDMenuActionResetMods, 0);
}
- (void)onMenuOpenInbox:(id)sender {
    goViewerOnMenuAction(self.viewerID, WDMenuActionOpenInbox, 0);
}

@end

// Forward global menu actions to whichever WDViewerWindow is active
@interface WDMenuRouter : NSObject
@end
@implementation WDMenuRouter
- (void)routeMode:(NSMenuItem *)it       { [wd_active_viewer() onMenuMode:it]; }
- (void)routeFPS:(NSMenuItem *)it        { [wd_active_viewer() onMenuFPS:it]; }
- (void)routeCmdMode:(NSMenuItem *)it    { [wd_active_viewer() onMenuCmdMode:it]; }
- (void)routeFull:(id)s                  { [wd_active_viewer() onMenuFullscreen:s]; }
- (void)routeSendWin:(id)s               { [wd_active_viewer() onMenuSendWin:s]; }
- (void)routeResetMods:(id)s             { [wd_active_viewer() onMenuResetMods:s]; }
- (void)routeOpenInbox:(id)s             { [wd_active_viewer() onMenuOpenInbox:s]; }
- (BOOL)validateMenuItem:(NSMenuItem *)menuItem {
    return wd_active_viewer() != nil;
}
@end

static WDMenuRouter *g_router = nil;

NSMenu *wd_viewer_build_control_menu(void) {
    g_router = [[WDMenuRouter alloc] init];
    g_ctrlMenu = [[NSMenu alloc] initWithTitle:@"远程控制"];

    NSMenuItem *fullIt = [[NSMenuItem alloc] initWithTitle:@"全屏 / 退出全屏" action:@selector(routeFull:) keyEquivalent:@"f"];
    fullIt.keyEquivalentModifierMask = NSEventModifierFlagCommand | NSEventModifierFlagControl;
    fullIt.target = g_router;
    [g_ctrlMenu addItem:fullIt];

    [g_ctrlMenu addItem:[NSMenuItem separatorItem]];

    NSMenuItem *monRoot = [[NSMenuItem alloc] initWithTitle:@"切换远程显示器" action:nil keyEquivalent:@""];
    g_monSubmenu = [[NSMenu alloc] initWithTitle:@"切换远程显示器"];
    [monRoot setSubmenu:g_monSubmenu];
    [g_ctrlMenu addItem:monRoot];

    [g_ctrlMenu addItem:[NSMenuItem separatorItem]];

    NSArray<NSString *> *modes = @[
        @"画质：自动（GPU H.264 极速无残影）",
        @"画质：流畅（省流低带宽）",
        @"画质：均衡（标准办公）",
        @"画质：超清（高码率原画）",
        @"画质：像素无损（静态设计模式）"
    ];
    for (int i = 0; i < 5; i++) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:modes[(NSUInteger)i] action:@selector(routeMode:) keyEquivalent:@""];
        it.tag = i;
        it.target = g_router;
        g_modeItems[i] = it;
        [g_ctrlMenu addItem:it];
    }

    [g_ctrlMenu addItem:[NSMenuItem separatorItem]];

    int fpsVals[3] = {30, 60, 120};
    NSArray<NSString *> *fpsNames = @[@"帧率：30 FPS", @"帧率：60 FPS", @"帧率：120 FPS（高刷流畅）"];
    for (int i = 0; i < 3; i++) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:fpsNames[(NSUInteger)i] action:@selector(routeFPS:) keyEquivalent:@""];
        it.tag = fpsVals[i];
        it.target = g_router;
        g_fpsItems[i] = it;
        [g_ctrlMenu addItem:it];
    }

    [g_ctrlMenu addItem:[NSMenuItem separatorItem]];

    NSArray<NSString *> *cmdNames = @[
        @"⌘ 键：智能自动（控 Win 为 Ctrl，控 Mac 为 ⌘）",
        @"⌘ 键：始终映射为 Ctrl（⌘C / ⌘V 复制粘贴）",
        @"⌘ 键：始终映射为 Win / Command 键"
    ];
    for (int i = 0; i < 3; i++) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:cmdNames[(NSUInteger)i] action:@selector(routeCmdMode:) keyEquivalent:@""];
        it.tag = i;
        it.target = g_router;
        g_cmdItems[i] = it;
        [g_ctrlMenu addItem:it];
    }

    [g_ctrlMenu addItem:[NSMenuItem separatorItem]];

    NSMenuItem *winKeyIt = [[NSMenuItem alloc] initWithTitle:@"发送 Windows 开始菜单键 (Win)" action:@selector(routeSendWin:) keyEquivalent:@""];
    winKeyIt.target = g_router;
    [g_ctrlMenu addItem:winKeyIt];

    NSMenuItem *rstIt = [[NSMenuItem alloc] initWithTitle:@"释放卡住的修饰键 (Ctrl/Alt/Win)" action:@selector(routeResetMods:) keyEquivalent:@""];
    rstIt.target = g_router;
    [g_ctrlMenu addItem:rstIt];

    NSMenuItem *inbIt = [[NSMenuItem alloc] initWithTitle:@"打开本机接收文件夹" action:@selector(routeOpenInbox:) keyEquivalent:@""];
    inbIt.target = g_router;
    [g_ctrlMenu addItem:inbIt];

    return g_ctrlMenu;
}

static BOOL wd_is_modifier_down_in_flags(uint16_t kc, NSEventModifierFlags fl) {
    switch (kc) {
    case 0x37: return (fl & NX_DEVICELCMDKEYMASK)   ? YES : ((fl & NSEventModifierFlagCommand) != 0);
    case 0x36: return (fl & NX_DEVICERCMDKEYMASK)   ? YES : ((fl & NSEventModifierFlagCommand) != 0);
    case 0x38: return (fl & NX_DEVICELSHIFTKEYMASK) ? YES : ((fl & NSEventModifierFlagShift) != 0);
    case 0x3C: return (fl & NX_DEVICERSHIFTKEYMASK) ? YES : ((fl & NSEventModifierFlagShift) != 0);
    case 0x3A: return (fl & NX_DEVICELALTKEYMASK)   ? YES : ((fl & NSEventModifierFlagOption) != 0);
    case 0x3D: return (fl & NX_DEVICERALTKEYMASK)   ? YES : ((fl & NSEventModifierFlagOption) != 0);
    case 0x3B: return (fl & NX_DEVICELCTLKEYMASK)   ? YES : ((fl & NSEventModifierFlagControl) != 0);
    case 0x3E: return (fl & NX_DEVICERCTLKEYMASK)   ? YES : ((fl & NSEventModifierFlagControl) != 0);
    default:   return NO;
    }
}

void wd_viewer_install_event_monitor(void) {
    NSEventMask mask = NSEventMaskKeyDown | NSEventMaskKeyUp | NSEventMaskFlagsChanged;
    [NSEvent addLocalMonitorForEventsMatchingMask:mask handler:^NSEvent *(NSEvent *ev) {
        NSWindow *w = ev.window ?: [NSApp keyWindow];
        if (![w isKindOfClass:[WDViewerWindow class]]) {
            return ev;
        }
        WDViewerWindow *vw = (WDViewerWindow *)w;
        uint16_t kc = ev.keyCode;
        NSEventModifierFlags fl = ev.modifierFlags;

        // Allow local Ctrl+Cmd+F (or Ctrl+Option+Return) for fullscreen, and Opt+Cmd+Q to quit.
        if (ev.type == NSEventTypeKeyDown) {
            if ((fl & NSEventModifierFlagCommand) && (fl & NSEventModifierFlagControl) && kc == 0x03 /*F*/) {
                [vw toggleFullScreen:nil];
                return nil;
            }
            if ((fl & NSEventModifierFlagControl) && (fl & NSEventModifierFlagOption) && kc == 0x24 /*Return*/) {
                [vw toggleFullScreen:nil];
                return nil;
            }
            if ((fl & NSEventModifierFlagCommand) && (fl & NSEventModifierFlagOption) && kc == 0x0C /*Q*/) {
                return ev;
            }
            goViewerOnKey(vw.viewerID, kc, 0);
            return nil;
        }
        if (ev.type == NSEventTypeKeyUp) {
            goViewerOnKey(vw.viewerID, kc, 1);
            return nil;
        }
        if (ev.type == NSEventTypeFlagsChanged) {
            if (kc == 0x39) { // CapsLock toggle tap
                goViewerOnKey(vw.viewerID, kc, 0);
                goViewerOnKey(vw.viewerID, kc, 1);
                return nil;
            }
            BOOL down = wd_is_modifier_down_in_flags(kc, fl);
            goViewerOnKey(vw.viewerID, kc, down ? 0 : 1);
            return nil;
        }
        return ev;
    }];
}

// ---- Viewer C API ----

int wd_viewer_create(int viewer_id, const char *title, int remote_w, int remote_h,
                     int mode, int fps, int cmd_mode) {
    NSString *t = title ? [NSString stringWithUTF8String:title] : @"WhiteDesk";
    __block int ok = 0;
    dispatch_block_t blk = ^{
        if (!g_viewers) g_viewers = [NSMutableDictionary dictionary];

        NSScreen *scr = [NSScreen mainScreen];
        NSRect vis = scr ? scr.visibleFrame : NSMakeRect(0, 0, 1440, 900);
        CGFloat maxW = vis.size.width * 0.90;
        CGFloat maxH = vis.size.height * 0.88;
        CGFloat cw = (remote_w > 0) ? (CGFloat)remote_w : 1280.0;
        CGFloat ch = (remote_h > 0) ? (CGFloat)remote_h : 720.0;
        if (cw > maxW || ch > maxH) {
            CGFloat s = MIN(maxW / cw, maxH / ch);
            cw = floor(cw * s);
            ch = floor(ch * s);
        }

        NSWindowStyleMask style = NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                                  NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable;
        WDViewerWindow *win = [[WDViewerWindow alloc] initWithContentRect:NSMakeRect(0, 0, cw, ch)
                                                                styleMask:style
                                                                  backing:NSBackingStoreBuffered
                                                                    defer:NO];
        win.viewerID = viewer_id;
        win.title = t;
        win.releasedWhenClosed = NO;
        win.collectionBehavior = NSWindowCollectionBehaviorFullScreenPrimary;
        win.backgroundColor = [NSColor blackColor];
        win.curMode = mode;
        win.curFPS = fps;
        win.curCmdMode = cmd_mode;

        WDViewerView *rv = [[WDViewerView alloc] initWithFrame:NSMakeRect(0, 0, cw, ch) viewerID:viewer_id];
        rv.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
        win.contentView = rv;
        win.remoteView = rv;
        win.delegate = win;

        g_viewers[@(viewer_id)] = win;
        [win center];
        [NSApp activateIgnoringOtherApps:YES];
        [win makeKeyAndOrderFront:nil];
        [win makeFirstResponder:rv];
        wd_refresh_menu_for_viewer(win);
        ok = 1;
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);
    return ok;
}

void *wd_viewer_get_video_layer(int viewer_id) {
    __block void *ptr = NULL;
    dispatch_block_t blk = ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (win && win.remoteView) {
            ptr = (__bridge void *)(win.remoteView->_videoLayer);
        }
    };
    if ([NSThread isMainThread]) blk();
    else dispatch_sync(dispatch_get_main_queue(), blk);
    return ptr;
}

void wd_viewer_set_title(int viewer_id, const char *title) {
    NSString *t = title ? [NSString stringWithUTF8String:title] : @"WhiteDesk";
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (win) win.title = t;
    });
}

void wd_viewer_fit_remote(int viewer_id, int remote_w, int remote_h) {
    if (remote_w <= 0 || remote_h <= 0) return;
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (!win || (win.styleMask & NSWindowStyleMaskFullScreen)) return;
        NSScreen *scr = win.screen ?: [NSScreen mainScreen];
        NSRect vis = scr ? scr.visibleFrame : NSMakeRect(0, 0, 1440, 900);
        CGFloat maxW = vis.size.width * 0.90;
        CGFloat maxH = vis.size.height * 0.86;
        CGFloat cw = (CGFloat)remote_w;
        CGFloat ch = (CGFloat)remote_h;
        if (cw > maxW || ch > maxH) {
            CGFloat s = MIN(maxW / cw, maxH / ch);
            cw = floor(cw * s);
            ch = floor(ch * s);
        } else if (scr && scr.backingScaleFactor >= 2.0 && cw >= 1920) {
            // On Retina Macs, scale initial window cleanly if pixel dimensions exceed logical screen
            if (cw > maxW || ch > maxH) {
                CGFloat s = MIN(maxW / cw, maxH / ch);
                cw = floor(cw * s);
                ch = floor(ch * s);
            }
        }
        [win setContentSize:NSMakeSize(cw, ch)];
        [win center];
    });
}

void wd_viewer_draw_bgra(int viewer_id, const uint8_t *bgra, int width, int height) {
    if (!bgra || width <= 0 || height <= 0) return;
    size_t byteLen = (size_t)width * (size_t)height * 4;
    NSData *copyData = [NSData dataWithBytes:bgra length:byteLen];
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (!win || !win.remoteView) return;
        CGColorSpaceRef cs = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
        CGDataProviderRef dp = CGDataProviderCreateWithCFData((__bridge CFDataRef)copyData);
        CGBitmapInfo bi = kCGBitmapByteOrder32Little | kCGImageAlphaNoneSkipFirst;
        CGImageRef img = CGImageCreate((size_t)width, (size_t)height, 8, 32, (size_t)width * 4,
                                       cs, bi, dp, NULL, false, kCGRenderingIntentDefault);
        CGDataProviderRelease(dp);
        CGColorSpaceRelease(cs);
        if (img) {
            [CATransaction begin];
            [CATransaction setDisableActions:YES];
            win.remoteView->_videoLayer.contents = (__bridge id)img;
            [CATransaction commit];
            CGImageRelease(img);
        }
    });
}

void wd_viewer_set_cursor(int viewer_id, int cursor_id) {
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (!win || !win.remoteView) return;
        win.remoteView->_cursorID = cursor_id;
        [win invalidateCursorRectsForView:win.remoteView];
        if ([NSApp keyWindow] == win) {
            [[win.remoteView currentNSCursor] set];
        }
    });
}

void wd_viewer_set_monitors(int viewer_id, const char *mon_lines, int current_idx) {
    NSString *raw = mon_lines ? [NSString stringWithUTF8String:mon_lines] : @"";
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (!win) return;
        if (raw.length > 0) {
            win.monitorTitles = [raw componentsSeparatedByString:@"\n"];
        } else {
            win.monitorTitles = @[];
        }
        win.curMonitor = current_idx;
        if (wd_active_viewer() == win) {
            wd_refresh_menu_for_viewer(win);
        }
    });
}

void wd_viewer_update_checks(int viewer_id, int mode, int fps, int cmd_mode) {
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (!win) return;
        win.curMode = mode;
        win.curFPS = fps;
        win.curCmdMode = cmd_mode;
        if (wd_active_viewer() == win) {
            wd_refresh_menu_for_viewer(win);
        }
    });
}

void wd_viewer_close(int viewer_id) {
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (win) {
            [g_viewers removeObjectForKey:@(viewer_id)];
            win.delegate = nil;
            [win close];
        }
    });
}
