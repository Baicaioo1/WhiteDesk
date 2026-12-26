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
    WDMenuActionToggleMax    = 9,
};

@interface WDNoFocusButton : NSButton
@end
@implementation WDNoFocusButton
- (BOOL)acceptsFirstResponder { return NO; }
@end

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
@property (nonatomic, strong) NSButton     *settingsBtn;
@property (nonatomic, assign) int           curMode;
@property (nonatomic, assign) int           curFPS;
@property (nonatomic, assign) int           curCmdMode;
@property (nonatomic, copy)   NSString     *curPreset;
@property (nonatomic, strong) NSArray<NSString *> *monitorTitles;
@property (nonatomic, assign) int           curMonitor;
@property (nonatomic, assign) BOOL          suppressBounds;
@property (nonatomic, assign) BOOL          isFullscreen;
@property (nonatomic, assign) NSRect        lastNormalFrame;
@property (nonatomic, assign) int           lastRemoteW;
@property (nonatomic, assign) int           lastRemoteH;
@end

static NSMutableDictionary<NSNumber *, WDViewerWindow *> *g_viewers = nil;
static NSMenu     *g_ctrlMenu = nil;
static NSMenu     *g_monSubmenu = nil;
static NSMenuItem *g_presetItems[7];
static NSMenuItem *g_modeItems[5];
static NSMenuItem *g_fpsItems[3];
static NSMenuItem *g_cmdItems[3];

static NSArray<NSString *> *wd_preset_keys(void) {
    return @[@"remember", @"fit", @"1:1", @"1280x720", @"1440x900", @"1600x900", @"1920x1080"];
}

static NSArray<NSString *> *wd_preset_titles(void) {
    return @[
        @"记忆上次窗口",
        @"自适应屏幕（90%）",
        @"原始像素 1:1",
        @"1280 × 720 (HD)",
        @"1440 × 900",
        @"1600 × 900",
        @"1920 × 1080 (FHD)"
    ];
}

static NSSize wd_calc_preset_content_size(NSString *preset, int remote_w, int remote_h, NSScreen *scr) {
    NSRect vis = scr ? scr.visibleFrame : NSMakeRect(0, 0, 1440, 900);
    CGFloat maxW = floor(vis.size.width * 0.96);
    CGFloat maxH = floor(vis.size.height * 0.94);
    CGFloat cw = 0, ch = 0;
    if ([preset isEqualToString:@"1280x720"]) {
        cw = 1280; ch = 720;
    } else if ([preset isEqualToString:@"1440x900"]) {
        cw = 1440; ch = 900;
    } else if ([preset isEqualToString:@"1600x900"]) {
        cw = 1600; ch = 900;
    } else if ([preset isEqualToString:@"1920x1080"]) {
        cw = 1920; ch = 1080;
    } else if ([preset isEqualToString:@"1:1"] && remote_w > 0 && remote_h > 0) {
        CGFloat scale = (scr && scr.backingScaleFactor > 1.0) ? scr.backingScaleFactor : 1.0;
        cw = floor((CGFloat)remote_w / scale + 0.5);
        ch = floor((CGFloat)remote_h / scale + 0.5);
    } else {
        maxW = floor(vis.size.width * 0.90);
        maxH = floor(vis.size.height * 0.88);
        cw = (remote_w > 0) ? (CGFloat)remote_w : 1280.0;
        ch = (remote_h > 0) ? (CGFloat)remote_h : 720.0;
    }
    if (cw > maxW || ch > maxH) {
        CGFloat s = MIN(maxW / MAX(1.0, cw), maxH / MAX(1.0, ch));
        cw = floor(cw * s);
        ch = floor(ch * s);
    }
    if (cw < 400) cw = 400;
    if (ch < 280) ch = 280;
    return NSMakeSize(cw, ch);
}

static NSRect wd_clamp_ns_rect(NSRect r, CGFloat minW, CGFloat minH) {
    if (r.size.width < minW) r.size.width = minW;
    if (r.size.height < minH) r.size.height = minH;
    NSScreen *best = nil;
    CGFloat bestArea = -1.0;
    for (NSScreen *s in [NSScreen screens]) {
        NSRect inter = NSIntersectionRect(r, s.visibleFrame);
        CGFloat area = inter.size.width * inter.size.height;
        if (inter.size.width >= 100 && inter.size.height >= 80 && area > bestArea) {
            bestArea = area;
            best = s;
        }
    }
    if (!best) best = [NSScreen mainScreen];
    if (!best) return r;
    NSRect vis = best.visibleFrame;
    if (r.size.width > vis.size.width) r.size.width = vis.size.width;
    if (r.size.height > vis.size.height) r.size.height = vis.size.height;
    if (bestArea < 0) {
        r.origin.x = vis.origin.x + floor((vis.size.width - r.size.width) / 2.0);
        r.origin.y = vis.origin.y + floor((vis.size.height - r.size.height) / 2.0);
    } else {
        if (r.origin.x < vis.origin.x) r.origin.x = vis.origin.x;
        if (NSMaxX(r) > NSMaxX(vis)) r.origin.x = NSMaxX(vis) - r.size.width;
        if (r.origin.y < vis.origin.y) r.origin.y = vis.origin.y;
        if (NSMaxY(r) > NSMaxY(vis)) r.origin.y = NSMaxY(vis) - r.size.height;
    }
    return r;
}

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
    NSArray<NSString *> *pkeys = wd_preset_keys();
    NSString *curP = vw.curPreset ?: @"remember";
    for (int i = 0; i < 7; i++) {
        if (g_presetItems[i]) {
            g_presetItems[i].state = [curP isEqualToString:pkeys[(NSUInteger)i]] ? NSControlStateValueOn : NSControlStateValueOff;
        }
    }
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

- (void)reportBoundsUserResized:(BOOL)userResized {
    if (self.suppressBounds || self.isFullscreen || self.miniaturized) return;
    BOOL zoomed = [self isZoomed];
    if (!zoomed) {
        self.lastNormalFrame = self.frame;
    }
    NSRect nf = (self.lastNormalFrame.size.width >= 320 && self.lastNormalFrame.size.height >= 200) ? self.lastNormalFrame : self.frame;
    goViewerOnBoundsChanged(self.viewerID,
                            (int)nf.origin.x, (int)nf.origin.y,
                            (int)nf.size.width, (int)nf.size.height,
                            zoomed ? 1 : 0, userResized ? 1 : 0);
}

- (void)windowWillEnterFullScreen:(NSNotification *)notification {
    self.isFullscreen = YES;
}

- (void)windowDidExitFullScreen:(NSNotification *)notification {
    self.isFullscreen = NO;
}

- (void)windowDidMove:(NSNotification *)notification {
    if (self.isVisible) {
        [self reportBoundsUserResized:NO];
    }
}

- (void)windowDidEndLiveResize:(NSNotification *)notification {
    [self reportBoundsUserResized:YES];
}

- (void)windowDidResize:(NSNotification *)notification {
    if (self.suppressBounds || self.isFullscreen || self.miniaturized || self.inLiveResize) return;
    if (![self isZoomed]) {
        self.lastNormalFrame = self.frame;
    }
    [self reportBoundsUserResized:NO];
}

- (void)windowWillClose:(NSNotification *)notification {
    [self reportBoundsUserResized:NO];
    int vid = self.viewerID;
    if (g_viewers) {
        [g_viewers removeObjectForKey:@(vid)];
    }
    goViewerOnClosed(vid);
}

// Menu item handlers
- (void)onMenuPreset:(NSMenuItem *)sender {
    NSString *key = (NSString *)sender.representedObject;
    if (!key) return;
    self.curPreset = key;
    wd_refresh_menu_for_viewer(self);
    char *cs = strdup(key.UTF8String);
    goViewerOnPresetAction(self.viewerID, cs);
    free(cs);
}
- (void)onMenuToggleMax:(id)sender {
    [self zoom:nil];
}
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

- (void)onSettingsButtonClicked:(NSButton *)btn {
    NSMenu *menu = [[NSMenu alloc] initWithTitle:@"设置"];

    // 1. Window size presets
    NSMenuItem *winRoot = [[NSMenuItem alloc] initWithTitle:@"窗口大小预设" action:nil keyEquivalent:@""];
    NSMenu *winSub = [[NSMenu alloc] initWithTitle:@"窗口大小预设"];
    NSArray<NSString *> *pkeys = wd_preset_keys();
    NSArray<NSString *> *ptitles = wd_preset_titles();
    NSString *curP = self.curPreset ?: @"remember";
    for (NSUInteger i = 0; i < pkeys.count; i++) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:ptitles[i] action:@selector(onMenuPreset:) keyEquivalent:@""];
        it.target = self;
        it.representedObject = pkeys[i];
        it.state = [curP isEqualToString:pkeys[i]] ? NSControlStateValueOn : NSControlStateValueOff;
        [winSub addItem:it];
    }
    [winSub addItem:[NSMenuItem separatorItem]];
    NSMenuItem *maxIt = [[NSMenuItem alloc] initWithTitle:([self isZoomed] ? @"还原窗口大小" : @"最大化窗口") action:@selector(onMenuToggleMax:) keyEquivalent:@""];
    maxIt.target = self;
    [winSub addItem:maxIt];
    NSMenuItem *fullIt = [[NSMenuItem alloc] initWithTitle:(self.isFullscreen ? @"退出全屏" : @"进入全屏 (⌃⌘F)") action:@selector(onMenuFullscreen:) keyEquivalent:@""];
    fullIt.target = self;
    [winSub addItem:fullIt];
    [winRoot setSubmenu:winSub];
    [menu addItem:winRoot];

    // 2. Video quality modes
    NSMenuItem *modeRoot = [[NSMenuItem alloc] initWithTitle:@"画质模式" action:nil keyEquivalent:@""];
    NSMenu *modeSub = [[NSMenu alloc] initWithTitle:@"画质模式"];
    NSArray<NSString *> *modes = @[
        @"自动（推荐 · 动态 38M）",
        @"流畅（省流 · 8M）",
        @"均衡（办公 · 22M）",
        @"超清（原画 · 60M）",
        @"像素无损（真无损分块）"
    ];
    for (int i = 0; i < 5; i++) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:modes[(NSUInteger)i] action:@selector(onMenuMode:) keyEquivalent:@""];
        it.tag = i;
        it.target = self;
        it.state = (self.curMode == i) ? NSControlStateValueOn : NSControlStateValueOff;
        [modeSub addItem:it];
    }
    [modeRoot setSubmenu:modeSub];
    [menu addItem:modeRoot];

    // 3. FPS caps
    NSMenuItem *fpsRoot = [[NSMenuItem alloc] initWithTitle:@"帧率上限" action:nil keyEquivalent:@""];
    NSMenu *fpsSub = [[NSMenu alloc] initWithTitle:@"帧率上限"];
    int fpsVals[3] = {30, 60, 120};
    NSArray<NSString *> *fpsNames = @[@"30 FPS", @"60 FPS", @"120 FPS（高刷流畅）"];
    int fpsBucket = (self.curFPS <= 30) ? 0 : ((self.curFPS <= 60) ? 1 : 2);
    for (int i = 0; i < 3; i++) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:fpsNames[(NSUInteger)i] action:@selector(onMenuFPS:) keyEquivalent:@""];
        it.tag = fpsVals[i];
        it.target = self;
        it.state = (fpsBucket == i) ? NSControlStateValueOn : NSControlStateValueOff;
        [fpsSub addItem:it];
    }
    [fpsRoot setSubmenu:fpsSub];
    [menu addItem:fpsRoot];

    // 4. Remote monitor switch
    NSMenuItem *monRoot = [[NSMenuItem alloc] initWithTitle:@"切换远程显示器" action:nil keyEquivalent:@""];
    NSMenu *monSub = [[NSMenu alloc] initWithTitle:@"切换远程显示器"];
    if (self.monitorTitles.count == 0) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:@"默认显示器" action:nil keyEquivalent:@""];
        it.enabled = NO;
        [monSub addItem:it];
    } else {
        for (NSUInteger i = 0; i < self.monitorTitles.count; i++) {
            NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:self.monitorTitles[i] action:@selector(onMenuMonitor:) keyEquivalent:@""];
            it.tag = (NSInteger)i;
            it.target = self;
            it.state = ((int)i == self.curMonitor) ? NSControlStateValueOn : NSControlStateValueOff;
            [monSub addItem:it];
        }
    }
    [monRoot setSubmenu:monSub];
    [menu addItem:monRoot];

    // 5. Command key mapping
    NSMenuItem *cmdRoot = [[NSMenuItem alloc] initWithTitle:@"⌘ 键映射" action:nil keyEquivalent:@""];
    NSMenu *cmdSub = [[NSMenu alloc] initWithTitle:@"⌘ 键映射"];
    NSArray<NSString *> *cmdNames = @[
        @"智能自动（控 Win 为 Ctrl，控 Mac 为 ⌘）",
        @"始终映射为 Ctrl（⌘C / ⌘V 复制粘贴）",
        @"始终映射为 Win / Command 键"
    ];
    for (int i = 0; i < 3; i++) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:cmdNames[(NSUInteger)i] action:@selector(onMenuCmdMode:) keyEquivalent:@""];
        it.tag = i;
        it.target = self;
        it.state = (self.curCmdMode == i) ? NSControlStateValueOn : NSControlStateValueOff;
        [cmdSub addItem:it];
    }
    [cmdRoot setSubmenu:cmdSub];
    [menu addItem:cmdRoot];

    [menu addItem:[NSMenuItem separatorItem]];

    NSMenuItem *winKeyIt = [[NSMenuItem alloc] initWithTitle:@"发送 Windows 开始菜单键 (Win)" action:@selector(onMenuSendWin:) keyEquivalent:@""];
    winKeyIt.target = self;
    [menu addItem:winKeyIt];

    NSMenuItem *rstIt = [[NSMenuItem alloc] initWithTitle:@"释放卡住的修饰键 (Ctrl/Alt/Win)" action:@selector(onMenuResetMods:) keyEquivalent:@""];
    rstIt.target = self;
    [menu addItem:rstIt];

    NSMenuItem *inbIt = [[NSMenuItem alloc] initWithTitle:@"打开本机接收文件夹" action:@selector(onMenuOpenInbox:) keyEquivalent:@""];
    inbIt.target = self;
    [menu addItem:inbIt];

    [menu popUpMenuPositioningItem:nil atLocation:NSMakePoint(0, btn.bounds.size.height + 4) inView:btn];
}

@end

// Forward global menu actions to whichever WDViewerWindow is active
@interface WDMenuRouter : NSObject
@end
@implementation WDMenuRouter
- (void)routePreset:(NSMenuItem *)it     { [wd_active_viewer() onMenuPreset:it]; }
- (void)routeToggleMax:(id)s             { [wd_active_viewer() onMenuToggleMax:s]; }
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

    NSMenuItem *presetRoot = [[NSMenuItem alloc] initWithTitle:@"窗口大小预设" action:nil keyEquivalent:@""];
    NSMenu *presetSub = [[NSMenu alloc] initWithTitle:@"窗口大小预设"];
    NSArray<NSString *> *pkeys = wd_preset_keys();
    NSArray<NSString *> *ptitles = wd_preset_titles();
    for (int i = 0; i < 7; i++) {
        NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:ptitles[(NSUInteger)i] action:@selector(routePreset:) keyEquivalent:@""];
        it.representedObject = pkeys[(NSUInteger)i];
        it.target = g_router;
        g_presetItems[i] = it;
        [presetSub addItem:it];
    }
    [presetSub addItem:[NSMenuItem separatorItem]];
    NSMenuItem *maxIt = [[NSMenuItem alloc] initWithTitle:@"最大化 / 还原窗口" action:@selector(routeToggleMax:) keyEquivalent:@""];
    maxIt.target = g_router;
    [presetSub addItem:maxIt];
    [presetRoot setSubmenu:presetSub];
    [g_ctrlMenu addItem:presetRoot];

    [g_ctrlMenu addItem:[NSMenuItem separatorItem]];

    NSMenuItem *monRoot = [[NSMenuItem alloc] initWithTitle:@"切换远程显示器" action:nil keyEquivalent:@""];
    g_monSubmenu = [[NSMenu alloc] initWithTitle:@"切换远程显示器"];
    [monRoot setSubmenu:g_monSubmenu];
    [g_ctrlMenu addItem:monRoot];

    [g_ctrlMenu addItem:[NSMenuItem separatorItem]];

    NSArray<NSString *> *modes = @[
        @"画质：自动（推荐 · 动态 38M）",
        @"画质：流畅（省流 · 8M）",
        @"画质：均衡（办公 · 22M）",
        @"画质：超清（原画 · 60M）",
        @"画质：像素无损（真无损分块）"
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
                     int mode, int fps, int cmd_mode, const char *preset,
                     int has_bounds, int bx, int by, int bw, int bh, int maximized) {
    NSString *t = title ? [NSString stringWithUTF8String:title] : @"WhiteDesk";
    NSString *p = (preset && preset[0]) ? [NSString stringWithUTF8String:preset] : @"remember";
    __block int ok = 0;
    dispatch_block_t blk = ^{
        if (!g_viewers) g_viewers = [NSMutableDictionary dictionary];

        NSScreen *scr = [NSScreen mainScreen];
        NSSize cs = wd_calc_preset_content_size(p, remote_w, remote_h, scr);

        NSWindowStyleMask style = NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                                  NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable;
        WDViewerWindow *win = [[WDViewerWindow alloc] initWithContentRect:NSMakeRect(0, 0, cs.width, cs.height)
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
        win.curPreset = p;
        win.lastRemoteW = remote_w;
        win.lastRemoteH = remote_h;
        win.suppressBounds = YES;

        WDViewerView *rv = [[WDViewerView alloc] initWithFrame:NSMakeRect(0, 0, cs.width, cs.height) viewerID:viewer_id];
        rv.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
        win.contentView = rv;
        win.remoteView = rv;
        win.delegate = win;

        // Right-aligned titlebar "设置 ▾" button
        NSView *accView = [[NSView alloc] initWithFrame:NSMakeRect(0, 0, 96, 28)];
        WDNoFocusButton *btn = [[WDNoFocusButton alloc] initWithFrame:NSMakeRect(4, 3, 86, 22)];
        btn.title = @"设置 ▾";
        btn.bezelStyle = NSBezelStyleTexturedRounded;
        btn.controlSize = NSControlSizeSmall;
        btn.font = [NSFont systemFontOfSize:11.5 weight:NSFontWeightMedium];
        btn.target = win;
        btn.action = @selector(onSettingsButtonClicked:);
        if (@available(macOS 11.0, *)) {
            NSImage *img = [NSImage imageWithSystemSymbolName:@"slider.horizontal.3" accessibilityDescription:@"设置"];
            if (img) {
                btn.image = img;
                btn.imagePosition = NSImageLeading;
            }
        }
        [accView addSubview:btn];
        NSTitlebarAccessoryViewController *acc = [[NSTitlebarAccessoryViewController alloc] init];
        acc.view = accView;
        acc.layoutAttribute = NSLayoutAttributeRight;
        [win addTitlebarAccessoryViewController:acc];
        win.settingsBtn = btn;

        if ([p isEqualToString:@"remember"] && has_bounds && bw >= 400 && bh >= 280) {
            NSRect target = wd_clamp_ns_rect(NSMakeRect((CGFloat)bx, (CGFloat)by, (CGFloat)bw, (CGFloat)bh), 400, 280);
            [win setFrame:target display:NO];
            win.lastNormalFrame = target;
            if (maximized) {
                [win zoom:nil];
            }
        } else if (has_bounds) {
            NSRect wf = win.frame;
            wf.origin = NSMakePoint((CGFloat)bx, (CGFloat)by);
            wf = wd_clamp_ns_rect(wf, 400, 280);
            [win setFrame:wf display:NO];
            win.lastNormalFrame = wf;
        } else {
            [win center];
            win.lastNormalFrame = win.frame;
        }

        g_viewers[@(viewer_id)] = win;
        [NSApp activateIgnoringOtherApps:YES];
        [win makeKeyAndOrderFront:nil];
        [win makeFirstResponder:rv];
        win.suppressBounds = NO;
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
        if (!win || win.isFullscreen) return;
        win.lastRemoteW = remote_w;
        win.lastRemoteH = remote_h;
        NSScreen *scr = win.screen ?: [NSScreen mainScreen];
        NSString *p = win.curPreset ?: @"fit";
        if ([p isEqualToString:@"remember"]) p = @"fit";
        NSSize cs = wd_calc_preset_content_size(p, remote_w, remote_h, scr);
        win.suppressBounds = YES;
        [win setContentSize:cs];
        NSRect wf = wd_clamp_ns_rect(win.frame, 400, 280);
        [win setFrame:wf display:YES];
        win.lastNormalFrame = wf;
        win.suppressBounds = NO;
        [win reportBoundsUserResized:NO];
    });
}

void wd_viewer_apply_size_preset(int viewer_id, const char *preset, int remote_w, int remote_h) {
    NSString *p = (preset && preset[0]) ? [NSString stringWithUTF8String:preset] : @"remember";
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (!win) return;
        win.curPreset = p;
        if (remote_w > 0) win.lastRemoteW = remote_w;
        if (remote_h > 0) win.lastRemoteH = remote_h;
        if (wd_active_viewer() == win) {
            wd_refresh_menu_for_viewer(win);
        }
        if ([p isEqualToString:@"remember"] || win.isFullscreen) return;
        win.suppressBounds = YES;
        if ([win isZoomed]) {
            [win zoom:nil];
        }
        NSScreen *scr = win.screen ?: [NSScreen mainScreen];
        NSSize cs = wd_calc_preset_content_size(p, win.lastRemoteW, win.lastRemoteH, scr);
        [win setContentSize:cs];
        NSRect wf = wd_clamp_ns_rect(win.frame, 400, 280);
        [win setFrame:wf display:YES animate:YES];
        win.lastNormalFrame = wf;
        win.suppressBounds = NO;
        [win reportBoundsUserResized:NO];
    });
}

void wd_viewer_toggle_maximize(int viewer_id) {
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (win && !win.isFullscreen) {
            [win zoom:nil];
        }
    });
}

static _Atomic uint64_t g_viewer_frame_gen = 0;

void wd_viewer_draw_bgra(int viewer_id, const uint8_t *bgra, int width, int height) {
    if (!bgra || width <= 0 || height <= 0) return;
    uint64_t myGen = __c11_atomic_fetch_add(&g_viewer_frame_gen, 1, __ATOMIC_RELAXED) + 1;
    size_t byteLen = (size_t)width * (size_t)height * 4;
    NSData *copyData = [NSData dataWithBytes:bgra length:byteLen];
    dispatch_async(dispatch_get_main_queue(), ^{
        if (__c11_atomic_load(&g_viewer_frame_gen, __ATOMIC_RELAXED) != myGen) return;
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

void wd_viewer_update_checks(int viewer_id, int mode, int fps, int cmd_mode, const char *preset) {
    NSString *p = (preset && preset[0]) ? [NSString stringWithUTF8String:preset] : nil;
    dispatch_async(dispatch_get_main_queue(), ^{
        WDViewerWindow *win = g_viewers[@(viewer_id)];
        if (!win) return;
        win.curMode = mode;
        win.curFPS = fps;
        win.curCmdMode = cmd_mode;
        if (p) win.curPreset = p;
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
