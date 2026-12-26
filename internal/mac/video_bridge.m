//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <QuartzCore/QuartzCore.h>
#import <VideoToolbox/VideoToolbox.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreVideo/CoreVideo.h>
#import <IOSurface/IOSurface.h>
#include <mach/mach_time.h>
#include <stdlib.h>
#include <string.h>
#include "video_bridge.h"

static double wd_now_ms(void) {
    static mach_timebase_info_data_t tb;
    if (tb.denom == 0) {
        mach_timebase_info(&tb);
    }
    return (double)mach_absolute_time() * (double)tb.numer / (double)tb.denom / 1e6;
}

static volatile int g_sck_perm_granted = 0;

int wd_mac_has_screen_permission(void) {
    if (g_sck_perm_granted) return 1;
    if (CGPreflightScreenCaptureAccess()) {
        g_sck_perm_granted = 1;
        return 1;
    }
    return 0;
}

int wd_mac_probe_screen_permission(void) {
    if (wd_mac_has_screen_permission()) return 1;
    __block BOOL granted = NO;
    dispatch_semaphore_t sem = dispatch_semaphore_create(0);
    [SCShareableContent getShareableContentExcludingDesktopWindows:NO
                                               onScreenWindowsOnly:YES
                                                 completionHandler:^(SCShareableContent *content, NSError *error) {
        if (content != nil && content.displays.count > 0 && error == nil) {
            granted = YES;
            g_sck_perm_granted = 1;
        }
        dispatch_semaphore_signal(sem);
    }];
    dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(2 * NSEC_PER_SEC)));
    return granted ? 1 : 0;
}

void wd_mac_open_screen_settings(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        NSURL *url = [NSURL URLWithString:@"x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"];
        if (url) {
            [[NSWorkspace sharedWorkspace] openURL:url];
        }
    });
}

int wd_mac_request_screen_permission(int *out_fast_denied) {
    if (out_fast_denied) *out_fast_denied = 0;
    double t0 = wd_now_ms();

    __block BOOL granted = NO;
    dispatch_semaphore_t sem = dispatch_semaphore_create(0);
    [SCShareableContent getShareableContentExcludingDesktopWindows:NO
                                               onScreenWindowsOnly:YES
                                                 completionHandler:^(SCShareableContent *content, NSError *error) {
        if (content != nil && content.displays.count > 0 && error == nil) {
            granted = YES;
            g_sck_perm_granted = 1;
        }
        dispatch_semaphore_signal(sem);
    }];
    dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(60 * NSEC_PER_SEC)));
    if (granted) {
        return 1;
    }
    if (CGPreflightScreenCaptureAccess()) {
        g_sck_perm_granted = 1;
        return 1;
    }
    // If TCC rejected in <400ms without showing a dialog, a prior decision or
    // stale ad-hoc CDHash from an older build is cached in TCC.db.
    if ((wd_now_ms() - t0) < 400.0 && out_fast_denied) {
        *out_fast_denied = 1;
    }
    return 0;
}

int wd_mac_list_displays(wd_mac_display_t *out, int max_count) {
    if (!out || max_count <= 0) return 0;
    CGDirectDisplayID ids[16];
    uint32_t count = 0;
    if (CGGetActiveDisplayList(16, ids, &count) != kCGErrorSuccess || count == 0) {
        return 0;
    }
    CGDirectDisplayID mainID = CGMainDisplayID();
    int n = 0;
    for (uint32_t i = 0; i < count && n < max_count; i++) {
        CGDirectDisplayID d = ids[i];
        CGRect b = CGDisplayBounds(d);
        if (b.size.width < 64 || b.size.height < 64) continue;

        size_t pw = CGDisplayPixelsWide(d);
        size_t ph = CGDisplayPixelsHigh(d);
        CGDisplayModeRef mode = CGDisplayCopyDisplayMode(d);
        if (mode) {
            size_t mw = CGDisplayModeGetPixelWidth(mode);
            size_t mh = CGDisplayModeGetPixelHeight(mode);
            if (mw >= 64 && mh >= 64) {
                pw = mw;
                ph = mh;
            }
            CGDisplayModeRelease(mode);
        }
        if (pw > 2560) {
            ph = (size_t)((double)ph * 2560.0 / (double)pw);
            pw = 2560;
        }
        int cw = ((int)pw) & ~1;
        int ch = ((int)ph) & ~1;
        if (cw < 64 || ch < 64) continue;

        out[n].display_id = d;
        out[n].pt_x = (int32_t)b.origin.x;
        out[n].pt_y = (int32_t)b.origin.y;
        out[n].pt_w = (int32_t)b.size.width;
        out[n].pt_h = (int32_t)b.size.height;
        out[n].cap_w = cw;
        out[n].cap_h = ch;
        out[n].primary = (d == mainID) ? 1 : 0;
        n++;
    }
    return n;
}

static volatile int g_cached_cursor_id = 1;
static volatile int g_cursor_query_inflight = 0;

int wd_mac_current_cursor_id(void) {
    static double lastCheckMs = 0;
    double now = wd_now_ms();
    if ((now - lastCheckMs) < 80.0 || g_cursor_query_inflight) {
        return g_cached_cursor_id;
    }
    lastCheckMs = now;
    g_cursor_query_inflight = 1;

    dispatch_async(dispatch_get_main_queue(), ^{
        @autoreleasepool {
            NSCursor *cur = [NSCursor currentSystemCursor];
            int id = 1; // Default to crisp local Arrow cursor
            if (cur) {
                static NSData *dIBeam = nil, *dHand = nil, *dCross = nil, *dWE = nil, *dNS = nil, *dNo = nil;
                static dispatch_once_t onceToken;
                dispatch_once(&onceToken, ^{
                    dIBeam = [[NSCursor IBeamCursor].image TIFFRepresentation];
                    dHand  = [[NSCursor pointingHandCursor].image TIFFRepresentation];
                    dCross = [[NSCursor crosshairCursor].image TIFFRepresentation];
                    dWE    = [[NSCursor resizeLeftRightCursor].image TIFFRepresentation];
                    dNS    = [[NSCursor resizeUpDownCursor].image TIFFRepresentation];
                    dNo    = [[NSCursor operationNotAllowedCursor].image TIFFRepresentation];
                });
                NSData *tiff = [cur.image TIFFRepresentation];
                if (tiff) {
                    if (dIBeam && [tiff isEqualToData:dIBeam])      id = 2;
                    else if (dHand && [tiff isEqualToData:dHand])   id = 12;
                    else if (dCross && [tiff isEqualToData:dCross]) id = 4;
                    else if (dWE && [tiff isEqualToData:dWE])       id = 8;
                    else if (dNS && [tiff isEqualToData:dNS])       id = 9;
                    else if (dNo && [tiff isEqualToData:dNo])       id = 11;
                }
            }
            g_cached_cursor_id = id;
            g_cursor_query_inflight = 0;
        }
    });
    return g_cached_cursor_id;
}

static SCDisplay *wd_find_sc_display(uint32_t display_id, char *err_buf, size_t err_cap) {
    __block SCShareableContent *foundContent = nil;
    __block NSError *foundErr = nil;
    dispatch_semaphore_t sem = dispatch_semaphore_create(0);
    [SCShareableContent getShareableContentExcludingDesktopWindows:NO
                                               onScreenWindowsOnly:YES
                                                 completionHandler:^(SCShareableContent *content, NSError *error) {
        foundContent = content;
        foundErr = error;
        dispatch_semaphore_signal(sem);
    }];
    dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(3 * NSEC_PER_SEC)));
    if (!foundContent || foundContent.displays.count == 0) {
        if (err_buf && err_cap > 0) {
            const char *msg = foundErr ? foundErr.localizedDescription.UTF8String : "no ScreenCaptureKit permission";
            snprintf(err_buf, err_cap, "未授予屏幕录制权限 (%s)", msg ? msg : "");
        }
        return nil;
    }
    g_sck_perm_granted = 1;
    for (SCDisplay *d in foundContent.displays) {
        if (d.displayID == display_id) {
            return d;
        }
    }
    return foundContent.displays.firstObject;
}

// ---- Hardware H.264 Capturer (ScreenCaptureKit NV12 -> VideoToolbox H.264) ----

@interface WDH264StreamDelegate : NSObject <SCStreamOutput, SCStreamDelegate> {
@public
    NSCondition     *_cond;
    CVPixelBufferRef _latestBuf;
    uint64_t         _frameSeq;
    uint64_t         _consumedSeq;
    int              _settleLeft;
    int              _dirtyRun;
    double           _lastKeyMs;
    double           _lastFrameOutMs;
    BOOL             _stopped;

    VTCompressionSessionRef _vt;
    int              _w;
    int              _h;
    int              _fps;
    int              _bitrate;
    int64_t          _ptsIdx;

    NSCondition     *_encCond;
    uint8_t         *_encBuf;
    int              _encCap;
    int              _encLen;
    int              _encKey;
    BOOL             _encDone;
}
@property (nonatomic, strong) SCStream *stream;
@property (nonatomic, strong) SCStreamConfiguration *streamConfig;
@property (nonatomic, strong) dispatch_queue_t sampleQueue;
@end

static void wd_vt_encode_cb(void *outputCallbackRefCon, void *sourceFrameRefCon,
                            OSStatus status, VTEncodeInfoFlags infoFlags,
                            CMSampleBufferRef sampleBuffer) {
    WDH264StreamDelegate *self = (__bridge WDH264StreamDelegate *)outputCallbackRefCon;
    if (!self) return;
    [self->_encCond lock];
    self->_encLen = 0;
    self->_encKey = 0;
    if (status == noErr && sampleBuffer && CMSampleBufferDataIsReady(sampleBuffer)) {
        BOOL isKey = YES;
        CFArrayRef attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, false);
        if (attachments && CFArrayGetCount(attachments) > 0) {
            CFDictionaryRef dict = (CFDictionaryRef)CFArrayGetValueAtIndex(attachments, 0);
            if (dict && CFDictionaryContainsKey(dict, kCMSampleAttachmentKey_NotSync)) {
                CFBooleanRef notSync = (CFBooleanRef)CFDictionaryGetValue(dict, kCMSampleAttachmentKey_NotSync);
                if (notSync == kCFBooleanTrue) isKey = NO;
            }
        }
        self->_encKey = isKey ? 1 : 0;

        size_t need = 0;
        CMFormatDescriptionRef fmt = CMSampleBufferGetFormatDescription(sampleBuffer);
        const uint8_t *sps = NULL, *pps = NULL;
        size_t spsLen = 0, ppsLen = 0;
        if (isKey && fmt) {
            CMVideoFormatDescriptionGetH264ParameterSetAtIndex(fmt, 0, &sps, &spsLen, NULL, NULL);
            CMVideoFormatDescriptionGetH264ParameterSetAtIndex(fmt, 1, &pps, &ppsLen, NULL, NULL);
            if (sps && spsLen > 0) need += 4 + spsLen;
            if (pps && ppsLen > 0) need += 4 + ppsLen;
        }

        CMBlockBufferRef block = CMSampleBufferGetDataBuffer(sampleBuffer);
        size_t totalLen = 0;
        char *dataPtr = NULL;
        if (block && CMBlockBufferGetDataPointer(block, 0, NULL, &totalLen, &dataPtr) == kCMBlockBufferNoErr && dataPtr) {
            need += totalLen + 64;
            if ((int)need > self->_encCap) {
                int newCap = (int)need * 2;
                uint8_t *nb = (uint8_t *)realloc(self->_encBuf, (size_t)newCap);
                if (nb) {
                    self->_encBuf = nb;
                    self->_encCap = newCap;
                }
            }
            if (self->_encBuf && (int)need <= self->_encCap) {
                static const uint8_t sc[4] = {0, 0, 0, 1};
                int pos = 0;
                if (isKey && sps && spsLen > 0) {
                    memcpy(self->_encBuf + pos, sc, 4); pos += 4;
                    memcpy(self->_encBuf + pos, sps, spsLen); pos += (int)spsLen;
                }
                if (isKey && pps && ppsLen > 0) {
                    memcpy(self->_encBuf + pos, sc, 4); pos += 4;
                    memcpy(self->_encBuf + pos, pps, ppsLen); pos += (int)ppsLen;
                }
                size_t off = 0;
                while (off + 4 <= totalLen) {
                    uint32_t naluLen = ((uint32_t)(uint8_t)dataPtr[off] << 24) |
                                       ((uint32_t)(uint8_t)dataPtr[off + 1] << 16) |
                                       ((uint32_t)(uint8_t)dataPtr[off + 2] << 8) |
                                       ((uint32_t)(uint8_t)dataPtr[off + 3]);
                    off += 4;
                    if (naluLen == 0 || off + naluLen > totalLen) break;
                    memcpy(self->_encBuf + pos, sc, 4); pos += 4;
                    memcpy(self->_encBuf + pos, dataPtr + off, naluLen); pos += (int)naluLen;
                    off += naluLen;
                }
                self->_encLen = pos;
            }
        }
    }
    self->_encDone = YES;
    [self->_encCond signal];
    [self->_encCond unlock];
}

static CFDataRef wd_srgb_icc_plist(void) {
    static CFDataRef cached = NULL;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        CGColorSpaceRef cs = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
        if (cs) {
            CFPropertyListRef plist = CGColorSpaceCopyPropertyList(cs);
            if (plist && CFGetTypeID(plist) == CFDataGetTypeID()) {
                cached = (CFDataRef)plist;
            } else {
                if (plist) CFRelease(plist);
            }
            CGColorSpaceRelease(cs);
        }
    });
    return cached;
}

@implementation WDH264StreamDelegate

- (void)applyVTRates {
    if (!_vt) return;
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_RealTime, kCFBooleanTrue);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_AllowFrameReordering, kCFBooleanFalse);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_ProfileLevel, kVTProfileLevel_H264_High_AutoLevel);
    // Tag H.264 VUI explicitly as BT.709 + IEC sRGB (1-13-1) so macOS/Windows decoders
    // never fall back to BT.601 or Apple's 1.96 QuickTime gamma curve.
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_ColorPrimaries, kCVImageBufferColorPrimaries_ITU_R_709_2);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_TransferFunction, kCVImageBufferTransferFunction_sRGB);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_YCbCrMatrix, kCVImageBufferYCbCrMatrix_ITU_R_709_2);

    int br = _bitrate > 0 ? _bitrate : 38000000;
    CFNumberRef avgNum = CFNumberCreate(NULL, kCFNumberIntType, &br);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_AverageBitRate, avgNum);
    CFRelease(avgNum);

    double bpp = (double)br / (double)((int64_t)MAX(1, _w) * (int64_t)MAX(1, _h));
    float qual = 0.86f;
    int maxQP = 22;
    int byteLimit = (int)((int64_t)br * 11 / 40);
    if (bpp >= 24.0) {
        qual = 0.96f;
        maxQP = 16;
        byteLimit = (int)((int64_t)br * 5 / 16);
    } else if (bpp >= 14.0) {
        qual = 0.86f;
        maxQP = 22;
        byteLimit = (int)((int64_t)br * 11 / 40);
    } else if (bpp >= 7.0) {
        qual = 0.76f;
        maxQP = 26;
        byteLimit = (int)((int64_t)br * 9 / 40);
    } else {
        qual = 0.55f;
        maxQP = 32;
        byteLimit = (int)((int64_t)br * 7 / 40);
    }
    int secWindow = 1;
    CFNumberRef nBytes = CFNumberCreate(NULL, kCFNumberIntType, &byteLimit);
    CFNumberRef nSec = CFNumberCreate(NULL, kCFNumberIntType, &secWindow);
    const void *vals[2] = { nBytes, nSec };
    CFArrayRef limits = CFArrayCreate(NULL, vals, 2, &kCFTypeArrayCallBacks);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_DataRateLimits, limits);
    CFRelease(limits);
    CFRelease(nBytes);
    CFRelease(nSec);

    CFNumberRef qualNum = CFNumberCreate(NULL, kCFNumberFloatType, &qual);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_Quality, qualNum);
    CFRelease(qualNum);

    CFNumberRef qpNum = CFNumberCreate(NULL, kCFNumberIntType, &maxQP);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_MaxAllowedFrameQP, qpNum);
    CFRelease(qpNum);

    int gop = (_fps > 40) ? (_fps / 2) : 30;
    CFNumberRef gopNum = CFNumberCreate(NULL, kCFNumberIntType, &gop);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_MaxKeyFrameInterval, gopNum);
    CFRelease(gopNum);

    int fpsVal = _fps > 0 ? _fps : 60;
    CFNumberRef fpsNum = CFNumberCreate(NULL, kCFNumberIntType, &fpsVal);
    VTSessionSetProperty(_vt, kVTCompressionPropertyKey_ExpectedFrameRate, fpsNum);
    CFRelease(fpsNum);
}

- (void)stream:(SCStream *)stream didOutputSampleBuffer:(CMSampleBufferRef)sampleBuffer ofType:(SCStreamOutputType)type {
    if (type != SCStreamOutputTypeScreen || !sampleBuffer) return;
    CFArrayRef attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, false);
    if (attachments && CFArrayGetCount(attachments) > 0) {
        NSDictionary *info = (__bridge NSDictionary *)CFArrayGetValueAtIndex(attachments, 0);
        NSNumber *st = info[SCStreamFrameInfoStatus];
        if (st && st.integerValue != SCFrameStatusComplete) {
            return;
        }
    }
    CVImageBufferRef img = CMSampleBufferGetImageBuffer(sampleBuffer);
    if (!img) return;

    CVPixelBufferRetain(img);
    [_cond lock];
    if (_latestBuf) {
        CVPixelBufferRelease(_latestBuf);
    }
    _latestBuf = img;
    _frameSeq++;
    [_cond signal];
    [_cond unlock];
}

- (void)stream:(SCStream *)stream didStopWithError:(NSError *)error {
    [_cond lock];
    _stopped = YES;
    [_cond broadcast];
    [_cond unlock];
}

- (void)shutdown {
    [_cond lock];
    _stopped = YES;
    [_cond broadcast];
    [_cond unlock];
    if (self.stream) {
        [self.stream removeStreamOutput:self type:SCStreamOutputTypeScreen error:nil];
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        [self.stream stopCaptureWithCompletionHandler:^(NSError *e) {
            dispatch_semaphore_signal(sem);
        }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(500 * NSEC_PER_MSEC)));
        self.stream = nil;
    }
    if (self.sampleQueue) {
        dispatch_sync(self.sampleQueue, ^{});
        self.sampleQueue = nil;
    }
    if (_vt) {
        VTCompressionSessionInvalidate(_vt);
        CFRelease(_vt);
        _vt = NULL;
    }
}

- (void)dealloc {
    if (_latestBuf) {
        CVPixelBufferRelease(_latestBuf);
        _latestBuf = NULL;
    }
    if (_vt) {
        VTCompressionSessionInvalidate(_vt);
        CFRelease(_vt);
        _vt = NULL;
    }
    if (_encBuf) {
        free(_encBuf);
        _encBuf = NULL;
    }
}
@end

void *wd_h264cap_open(uint32_t display_id, int width, int height, int fps, int bitrate, char *err_buf, size_t err_cap) {
    @autoreleasepool {
        if (!CGPreflightScreenCaptureAccess()) {
            CGRequestScreenCaptureAccess();
        }
        SCDisplay *disp = wd_find_sc_display(display_id, err_buf, err_cap);
        if (!disp) return NULL;

        if (fps <= 0) fps = 60;
        if (bitrate <= 0) bitrate = 25000000;

        WDH264StreamDelegate *cap = [[WDH264StreamDelegate alloc] init];
        cap->_cond = [[NSCondition alloc] init];
        cap->_encCond = [[NSCondition alloc] init];
        cap->_w = width;
        cap->_h = height;
        cap->_fps = fps;
        cap->_bitrate = bitrate;

        NSDictionary *encSpec = @{
            (__bridge NSString *)kVTVideoEncoderSpecification_EnableLowLatencyRateControl: @YES,
        };
        OSStatus st = VTCompressionSessionCreate(
            NULL, width, height, kCMVideoCodecType_H264,
            (__bridge CFDictionaryRef)encSpec, NULL, NULL,
            wd_vt_encode_cb, (__bridge void *)cap, &cap->_vt);
        if (st != noErr || !cap->_vt) {
            st = VTCompressionSessionCreate(
                NULL, width, height, kCMVideoCodecType_H264,
                NULL, NULL, NULL,
                wd_vt_encode_cb, (__bridge void *)cap, &cap->_vt);
        }
        if (st != noErr || !cap->_vt) {
            if (err_buf && err_cap > 0) snprintf(err_buf, err_cap, "VTCompressionSessionCreate failed (%d)", (int)st);
            return NULL;
        }
        [cap applyVTRates];
        VTCompressionSessionPrepareToEncodeFrames(cap->_vt);

        SCContentFilter *filter = [[SCContentFilter alloc] initWithDisplay:disp excludingWindows:@[]];
        SCStreamConfiguration *cfg = [[SCStreamConfiguration alloc] init];
        cfg.width = (size_t)width;
        cfg.height = (size_t)height;
        // Capture SDR sRGB BGRA so ScreenCaptureKit color-manages P3/XDR displays to
        // canonical sRGB before VideoToolbox converts to BT.709 NV12 (1-13-1 VUI).
        cfg.pixelFormat = kCVPixelFormatType_32BGRA;
        cfg.colorSpaceName = kCGColorSpaceSRGB;
#if __MAC_OS_X_VERSION_MAX_ALLOWED >= 150000
        if (@available(macOS 15.0, *)) {
            cfg.captureDynamicRange = SCCaptureDynamicRangeSDR;
        }
#endif
        cfg.showsCursor = NO;
        cfg.queueDepth = 3;
        cfg.minimumFrameInterval = CMTimeMake(1, fps);

        cap.streamConfig = cfg;
        cap.sampleQueue = dispatch_queue_create("com.whitedesk.sck.h264", DISPATCH_QUEUE_SERIAL);
        cap.stream = [[SCStream alloc] initWithFilter:filter configuration:cfg delegate:cap];
        NSError *addErr = nil;
        if (![cap.stream addStreamOutput:cap type:SCStreamOutputTypeScreen sampleHandlerQueue:cap.sampleQueue error:&addErr]) {
            [cap shutdown];
            if (err_buf && err_cap > 0) snprintf(err_buf, err_cap, "addStreamOutput failed");
            return NULL;
        }

        __block NSError *startErr = nil;
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        [cap.stream startCaptureWithCompletionHandler:^(NSError *error) {
            startErr = error;
            dispatch_semaphore_signal(sem);
        }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(3 * NSEC_PER_SEC)));
        if (startErr) {
            [cap shutdown];
            if (err_buf && err_cap > 0) snprintf(err_buf, err_cap, "启动屏幕录制失败: %s", startErr.localizedDescription.UTF8String);
            return NULL;
        }

        // Wait up to 800ms for initial desktop frame.
        [cap->_cond lock];
        if (!cap->_latestBuf) {
            [cap->_cond waitUntilDate:[NSDate dateWithTimeIntervalSinceNow:0.8]];
        }
        BOOL ok = (cap->_latestBuf != NULL);
        [cap->_cond unlock];
        if (!ok) {
            [cap shutdown];
            if (err_buf && err_cap > 0) snprintf(err_buf, err_cap, "未收到屏幕画面，请检查系统屏幕录制权限");
            return NULL;
        }
        return (void *)CFBridgingRetain(cap);
    }
}

void wd_h264cap_set_rate(void *handle, int fps, int bitrate) {
    if (!handle) return;
    @autoreleasepool {
        WDH264StreamDelegate *cap = (__bridge WDH264StreamDelegate *)handle;
        if (fps > 0) cap->_fps = fps;
        if (bitrate > 0) cap->_bitrate = bitrate;
        [cap applyVTRates];
        if (cap.stream && cap.streamConfig && fps > 0) {
            cap.streamConfig.minimumFrameInterval = CMTimeMake(1, fps);
            [cap.stream updateConfiguration:cap.streamConfig completionHandler:^(NSError *e) {}];
        }
    }
}

int wd_h264cap_next(void *handle, int wait_ms, int force_idr,
                    uint8_t **out_data, int *out_len, int *out_key,
                    double *out_cap_ms, double *out_enc_ms) {
    if (!handle || !out_data || !out_len || !out_key) return -1;
    @autoreleasepool {
        WDH264StreamDelegate *cap = (__bridge WDH264StreamDelegate *)handle;
        if (!force_idr && cap->_fps > 0 && cap->_lastFrameOutMs > 0) {
            double minIv = (1000.0 / (double)cap->_fps) - 1.5;
            double elapsed = wd_now_ms() - cap->_lastFrameOutMs;
            if (elapsed < minIv) {
                usleep((useconds_t)((minIv - elapsed) * 1000.0));
            }
        }
        double t0 = wd_now_ms();
        CVPixelBufferRef pix = NULL;

        [cap->_cond lock];
        if (cap->_stopped) {
            [cap->_cond unlock];
            return -1;
        }
        if (cap->_frameSeq == cap->_consumedSeq && wait_ms > 0) {
            [cap->_cond waitUntilDate:[NSDate dateWithTimeIntervalSinceNow:(double)wait_ms / 1000.0]];
        }
        if (cap->_stopped) {
            [cap->_cond unlock];
            return -1;
        }
        BOOL updated = (cap->_frameSeq != cap->_consumedSeq);
        if (updated) {
            cap->_consumedSeq = cap->_frameSeq;
            cap->_dirtyRun++;
            cap->_settleLeft = 4;
            pix = CVPixelBufferRetain(cap->_latestBuf);
        } else if ((force_idr || cap->_settleLeft > 0) && cap->_latestBuf) {
            if (!force_idr && cap->_settleLeft > 0) {
                cap->_settleLeft--;
                // Force a clean keyframe on the final settle tick so P_Skip
                // macroblocks never leave quantization trails frozen on screen!
                if (cap->_settleLeft == 0 && cap->_dirtyRun > 0 && (t0 - cap->_lastKeyMs) >= 200.0) {
                    force_idr = 1;
                }
            }
            pix = CVPixelBufferRetain(cap->_latestBuf);
        }
        [cap->_cond unlock];

        if (!pix) {
            *out_data = NULL;
            *out_len = 0;
            *out_key = 0;
            return 0;
        }
        if (out_cap_ms) *out_cap_ms = wd_now_ms() - t0;

        double t1 = wd_now_ms();
        NSDictionary *frameOpts = nil;
        if (force_idr) {
            frameOpts = @{ (__bridge NSString *)kVTEncodeFrameOptionKey_ForceKeyFrame: @YES };
        }
        CMTime pts = CMTimeMake(cap->_ptsIdx++, cap->_fps > 0 ? cap->_fps : 60);
        CMTime dur = CMTimeMake(1, cap->_fps > 0 ? cap->_fps : 60);

        [cap->_encCond lock];
        cap->_encDone = NO;
        cap->_encLen = 0;
        [cap->_encCond unlock];

        CFTypeRef cpAtt = CVBufferCopyAttachment(pix, kCVImageBufferColorPrimariesKey, NULL);
        if (cpAtt) {
            CFRelease(cpAtt);
        } else {
            CVBufferSetAttachment(pix, kCVImageBufferColorPrimariesKey, kCVImageBufferColorPrimaries_ITU_R_709_2, kCVAttachmentMode_ShouldPropagate);
        }
        CFTypeRef tfAtt = CVBufferCopyAttachment(pix, kCVImageBufferTransferFunctionKey, NULL);
        if (tfAtt) {
            CFRelease(tfAtt);
        } else {
            CVBufferSetAttachment(pix, kCVImageBufferTransferFunctionKey, kCVImageBufferTransferFunction_sRGB, kCVAttachmentMode_ShouldPropagate);
        }

        OSStatus st = VTCompressionSessionEncodeFrame(
            cap->_vt, pix, pts, dur,
            (__bridge CFDictionaryRef)frameOpts, NULL, NULL);
        CVPixelBufferRelease(pix);
        if (st != noErr) return -1;
        VTCompressionSessionCompleteFrames(cap->_vt, pts);

        [cap->_encCond lock];
        if (!cap->_encDone) {
            [cap->_encCond waitUntilDate:[NSDate dateWithTimeIntervalSinceNow:0.3]];
        }
        int len = cap->_encLen;
        int key = cap->_encKey;
        uint8_t *cp = NULL;
        if (len > 0 && cap->_encBuf) {
            cp = (uint8_t *)malloc((size_t)len);
            if (cp) memcpy(cp, cap->_encBuf, (size_t)len);
        }
        [cap->_encCond unlock];

        if (out_enc_ms) *out_enc_ms = wd_now_ms() - t1;
        if (!cp || len <= 0) {
            if (cp) free(cp);
            *out_data = NULL;
            *out_len = 0;
            return 0;
        }
        *out_data = cp;
        *out_len = len;
        *out_key = key;
        cap->_lastFrameOutMs = wd_now_ms();
        if (key || force_idr) {
            cap->_lastKeyMs = cap->_lastFrameOutMs;
            cap->_dirtyRun = 0;
        }
        return 1;
    }
}

void wd_h264cap_close(void *handle) {
    if (!handle) return;
    @autoreleasepool {
        WDH264StreamDelegate *cap = (__bridge_transfer WDH264StreamDelegate *)handle;
        [cap shutdown];
    }
}

// ---- BGRA Fallback Capturer (for Lossless Tile Mode) ----

@interface WDBGRAStreamDelegate : NSObject <SCStreamOutput, SCStreamDelegate> {
@public
    NSCondition     *_cond;
    CVPixelBufferRef _latestBuf;
    uint64_t         _frameSeq;
    uint64_t         _consumedSeq;
    int              _w;
    int              _h;
    BOOL             _stopped;
}
@property (nonatomic, strong) SCStream *stream;
@property (nonatomic, strong) dispatch_queue_t sampleQueue;
@end

@implementation WDBGRAStreamDelegate
- (void)stream:(SCStream *)stream didOutputSampleBuffer:(CMSampleBufferRef)sampleBuffer ofType:(SCStreamOutputType)type {
    if (type != SCStreamOutputTypeScreen || !sampleBuffer) return;
    CFArrayRef attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, false);
    if (attachments && CFArrayGetCount(attachments) > 0) {
        NSDictionary *info = (__bridge NSDictionary *)CFArrayGetValueAtIndex(attachments, 0);
        NSNumber *st = info[SCStreamFrameInfoStatus];
        if (st && st.integerValue != SCFrameStatusComplete) return;
    }
    CVImageBufferRef img = CMSampleBufferGetImageBuffer(sampleBuffer);
    if (!img) return;
    CVPixelBufferRetain(img);
    [_cond lock];
    if (_latestBuf) CVPixelBufferRelease(_latestBuf);
    _latestBuf = img;
    _frameSeq++;
    [_cond signal];
    [_cond unlock];
}
- (void)stream:(SCStream *)stream didStopWithError:(NSError *)error {
    [_cond lock];
    _stopped = YES;
    [_cond broadcast];
    [_cond unlock];
}
- (void)shutdown {
    [_cond lock];
    _stopped = YES;
    [_cond broadcast];
    [_cond unlock];
    if (self.stream) {
        [self.stream removeStreamOutput:self type:SCStreamOutputTypeScreen error:nil];
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        [self.stream stopCaptureWithCompletionHandler:^(NSError *e) {
            dispatch_semaphore_signal(sem);
        }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(500 * NSEC_PER_MSEC)));
        self.stream = nil;
    }
    if (self.sampleQueue) {
        dispatch_sync(self.sampleQueue, ^{});
        self.sampleQueue = nil;
    }
}
- (void)dealloc {
    if (_latestBuf) {
        CVPixelBufferRelease(_latestBuf);
        _latestBuf = NULL;
    }
}
@end

void *wd_bgracap_open(uint32_t display_id, int width, int height, char *err_buf, size_t err_cap) {
    @autoreleasepool {
        SCDisplay *disp = wd_find_sc_display(display_id, err_buf, err_cap);
        if (!disp) return NULL;
        WDBGRAStreamDelegate *cap = [[WDBGRAStreamDelegate alloc] init];
        cap->_cond = [[NSCondition alloc] init];
        cap->_w = width;
        cap->_h = height;

        SCContentFilter *filter = [[SCContentFilter alloc] initWithDisplay:disp excludingWindows:@[]];
        SCStreamConfiguration *cfg = [[SCStreamConfiguration alloc] init];
        cfg.width = (size_t)width;
        cfg.height = (size_t)height;
        cfg.pixelFormat = kCVPixelFormatType_32BGRA;
        cfg.colorSpaceName = kCGColorSpaceSRGB;
#if __MAC_OS_X_VERSION_MAX_ALLOWED >= 150000
        if (@available(macOS 15.0, *)) {
            cfg.captureDynamicRange = SCCaptureDynamicRangeSDR;
        }
#endif
        cfg.showsCursor = NO;
        cfg.queueDepth = 3;
        cfg.minimumFrameInterval = CMTimeMake(1, 60);

        cap.sampleQueue = dispatch_queue_create("com.whitedesk.sck.bgra", DISPATCH_QUEUE_SERIAL);
        cap.stream = [[SCStream alloc] initWithFilter:filter configuration:cfg delegate:cap];
        if (![cap.stream addStreamOutput:cap type:SCStreamOutputTypeScreen sampleHandlerQueue:cap.sampleQueue error:nil]) {
            [cap shutdown];
            return NULL;
        }
        __block NSError *startErr = nil;
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        [cap.stream startCaptureWithCompletionHandler:^(NSError *error) {
            startErr = error;
            dispatch_semaphore_signal(sem);
        }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(3 * NSEC_PER_SEC)));
        if (startErr) {
            [cap shutdown];
            return NULL;
        }

        [cap->_cond lock];
        if (!cap->_latestBuf) {
            [cap->_cond waitUntilDate:[NSDate dateWithTimeIntervalSinceNow:0.8]];
        }
        BOOL ok = (cap->_latestBuf != NULL);
        [cap->_cond unlock];
        if (!ok) {
            [cap shutdown];
            return NULL;
        }
        return (void *)CFBridgingRetain(cap);
    }
}

int wd_bgracap_capture(void *handle, uint8_t *dst, int dst_len, int *out_unchanged) {
    if (!handle || !dst || !out_unchanged) return -1;
    @autoreleasepool {
        WDBGRAStreamDelegate *cap = (__bridge WDBGRAStreamDelegate *)handle;
        int need = cap->_w * cap->_h * 4;
        if (dst_len < need) return -1;

        CVPixelBufferRef pix = NULL;
        [cap->_cond lock];
        if (cap->_stopped || !cap->_latestBuf) {
            [cap->_cond unlock];
            return -1;
        }
        if (cap->_frameSeq == cap->_consumedSeq && cap->_consumedSeq > 0) {
            *out_unchanged = 1;
            [cap->_cond unlock];
            return 0;
        }
        *out_unchanged = 0;
        cap->_consumedSeq = cap->_frameSeq;
        pix = CVPixelBufferRetain(cap->_latestBuf);
        [cap->_cond unlock];

        CVPixelBufferLockBaseAddress(pix, kCVPixelBufferLock_ReadOnly);
        uint8_t *base = (uint8_t *)CVPixelBufferGetBaseAddress(pix);
        size_t stride = CVPixelBufferGetBytesPerRow(pix);
        size_t rowBytes = (size_t)cap->_w * 4;
        if (base) {
            for (int y = 0; y < cap->_h; y++) {
                memcpy(dst + (size_t)y * rowBytes, base + (size_t)y * stride, rowBytes);
            }
        }
        CVPixelBufferUnlockBaseAddress(pix, kCVPixelBufferLock_ReadOnly);
        CVPixelBufferRelease(pix);
        return 0;
    }
}

void wd_bgracap_close(void *handle) {
    if (!handle) return;
    @autoreleasepool {
        WDBGRAStreamDelegate *cap = (__bridge_transfer WDBGRAStreamDelegate *)handle;
        if (cap.stream) {
            dispatch_semaphore_t sem = dispatch_semaphore_create(0);
            [cap.stream stopCaptureWithCompletionHandler:^(NSError *e) {
                dispatch_semaphore_signal(sem);
            }];
            dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(500 * NSEC_PER_MSEC)));
            cap.stream = nil;
        }
    }
}

// ---- Hardware H.264 Decoder -> CALayer IOSurface Zero-Copy Renderer ----

@interface WDH264DecoderSink : NSObject {
@public
    CALayer                   *_layer;
    CMVideoFormatDescriptionRef _fmt;
    VTDecompressionSessionRef   _vt;
    NSData                     *_sps;
    NSData                     *_pps;
    CVPixelBufferRef            _decodedPix;
    CVPixelBufferRef            _presentedPix;
}
@end

static void wd_vt_decode_cb(void *decompressionOutputRefCon, void *sourceFrameRefCon,
                            OSStatus status, VTDecodeInfoFlags infoFlags,
                            CVImageBufferRef imageBuffer,
                            CMTime presentationTimeStamp, CMTime presentationDuration) {
    WDH264DecoderSink *self = (__bridge WDH264DecoderSink *)decompressionOutputRefCon;
    if (!self || status != noErr || !imageBuffer) return;
    CVPixelBufferRetain(imageBuffer);
    if (self->_decodedPix) {
        CVPixelBufferRelease(self->_decodedPix);
    }
    self->_decodedPix = imageBuffer;
}

@implementation WDH264DecoderSink
- (void)resetSession {
    if (_vt) {
        VTDecompressionSessionInvalidate(_vt);
        CFRelease(_vt);
        _vt = NULL;
    }
    if (_fmt) {
        CFRelease(_fmt);
        _fmt = NULL;
    }
    if (_decodedPix) {
        CVPixelBufferRelease(_decodedPix);
        _decodedPix = NULL;
    }
    @synchronized(self) {
        if (_layer) {
            CALayer *l = _layer;
            dispatch_async(dispatch_get_main_queue(), ^{
                [CATransaction begin];
                [CATransaction setDisableActions:YES];
                l.contents = nil;
                [CATransaction commit];
            });
        }
        if (_presentedPix) {
            IOSurfaceRef oldSurf = CVPixelBufferGetIOSurface(_presentedPix);
            if (oldSurf) {
                IOSurfaceDecrementUseCount(oldSurf);
            }
            CVPixelBufferRelease(_presentedPix);
            _presentedPix = NULL;
        }
    }
    _sps = nil;
    _pps = nil;
}
- (void)dealloc {
    [self resetSession];
}
@end

void *wd_h264sink_create(void *ca_layer_ptr) {
    @autoreleasepool {
        WDH264DecoderSink *sink = [[WDH264DecoderSink alloc] init];
        if (ca_layer_ptr) {
            sink->_layer = (__bridge CALayer *)ca_layer_ptr;
        }
        return (void *)CFBridgingRetain(sink);
    }
}

int wd_h264sink_reset(void *handle, int width, int height) {
    if (!handle) return -1;
    @autoreleasepool {
        WDH264DecoderSink *sink = (__bridge WDH264DecoderSink *)handle;
        [sink resetSession];
        return 0;
    }
}

// Helper: find next Annex-B start code (00 00 01 or 00 00 00 01).
static int wd_find_sc(const uint8_t *p, int start, int len, int *sc_len) {
    for (int i = start; i + 3 <= len; i++) {
        if (p[i] == 0 && p[i + 1] == 0) {
            if (p[i + 2] == 1) {
                *sc_len = 3;
                return i;
            }
            if (i + 4 <= len && p[i + 2] == 0 && p[i + 3] == 1) {
                *sc_len = 4;
                return i;
            }
        }
    }
    return -1;
}

int wd_h264sink_decode(void *handle, const uint8_t *au, int au_len,
                       double *out_dec_ms, double *out_paint_ms) {
    if (!handle || !au || au_len < 4) return -1;
    @autoreleasepool {
        WDH264DecoderSink *sink = (__bridge WDH264DecoderSink *)handle;
        double t0 = wd_now_ms();

        NSMutableData *avcc = [NSMutableData dataWithCapacity:(NSUInteger)au_len];
        NSData *newSPS = nil;
        NSData *newPPS = nil;

        int scLen = 0;
        int pos = wd_find_sc(au, 0, au_len, &scLen);
        while (pos >= 0) {
            int naluStart = pos + scLen;
            int nextScLen = 0;
            int nextPos = wd_find_sc(au, naluStart, au_len, &nextScLen);
            int naluEnd = (nextPos >= 0) ? nextPos : au_len;
            while (naluEnd > naluStart && au[naluEnd - 1] == 0) {
                naluEnd--;
            }
            int naluLen = naluEnd - naluStart;
            if (naluLen > 0) {
                uint8_t naluType = au[naluStart] & 0x1F;
                if (naluType == 7) {
                    newSPS = [NSData dataWithBytes:au + naluStart length:(NSUInteger)naluLen];
                } else if (naluType == 8) {
                    newPPS = [NSData dataWithBytes:au + naluStart length:(NSUInteger)naluLen];
                } else if (naluType != 9) { // keep SEI + VCL slices, skip AUD
                    uint8_t be[4] = {
                        (uint8_t)((naluLen >> 24) & 0xFF),
                        (uint8_t)((naluLen >> 16) & 0xFF),
                        (uint8_t)((naluLen >> 8) & 0xFF),
                        (uint8_t)(naluLen & 0xFF),
                    };
                    [avcc appendBytes:be length:4];
                    [avcc appendBytes:au + naluStart length:(NSUInteger)naluLen];
                }
            }
            pos = nextPos;
            scLen = nextScLen;
        }

        BOOL fmtChanged = NO;
        if (newSPS && ![newSPS isEqualToData:sink->_sps]) {
            sink->_sps = newSPS;
            fmtChanged = YES;
        }
        if (newPPS && ![newPPS isEqualToData:sink->_pps]) {
            sink->_pps = newPPS;
            fmtChanged = YES;
        }
        if (fmtChanged && sink->_sps && sink->_pps) {
            if (sink->_vt) {
                VTDecompressionSessionInvalidate(sink->_vt);
                CFRelease(sink->_vt);
                sink->_vt = NULL;
            }
            if (sink->_fmt) {
                CFRelease(sink->_fmt);
                sink->_fmt = NULL;
            }
            const uint8_t *paramPtrs[2] = { (const uint8_t *)sink->_sps.bytes, (const uint8_t *)sink->_pps.bytes };
            const size_t paramLens[2] = { sink->_sps.length, sink->_pps.length };
            OSStatus fst = CMVideoFormatDescriptionCreateFromH264ParameterSets(
                NULL, 2, paramPtrs, paramLens, 4, &sink->_fmt);
            if (fst != noErr || !sink->_fmt) return -1;

            // If incoming SPS omits VUI color tags (e.g. Windows NVENC or legacy builds),
            // patch the format description to BT.709 + IEC sRGB (1-13-1) so VideoToolbox
            // never guesses SMPTE_C / BT.601 or Apple 1.96 gamma.
            if (!CMFormatDescriptionGetExtension(sink->_fmt, kCMFormatDescriptionExtension_ColorPrimaries) ||
                !CMFormatDescriptionGetExtension(sink->_fmt, kCMFormatDescriptionExtension_TransferFunction) ||
                !CMFormatDescriptionGetExtension(sink->_fmt, kCMFormatDescriptionExtension_YCbCrMatrix)) {
                CFDictionaryRef origExts = CMFormatDescriptionGetExtensions(sink->_fmt);
                NSMutableDictionary *exts = [((__bridge NSDictionary *)origExts ?: @{}) mutableCopy];
                if (!exts[(__bridge NSString *)kCMFormatDescriptionExtension_ColorPrimaries]) {
                    exts[(__bridge NSString *)kCMFormatDescriptionExtension_ColorPrimaries] = (__bridge NSString *)kCVImageBufferColorPrimaries_ITU_R_709_2;
                }
                if (!exts[(__bridge NSString *)kCMFormatDescriptionExtension_TransferFunction]) {
                    exts[(__bridge NSString *)kCMFormatDescriptionExtension_TransferFunction] = (__bridge NSString *)kCVImageBufferTransferFunction_sRGB;
                }
                if (!exts[(__bridge NSString *)kCMFormatDescriptionExtension_YCbCrMatrix]) {
                    exts[(__bridge NSString *)kCMFormatDescriptionExtension_YCbCrMatrix] = (__bridge NSString *)kCVImageBufferYCbCrMatrix_ITU_R_709_2;
                }
                CMVideoDimensions dims = CMVideoFormatDescriptionGetDimensions(sink->_fmt);
                CMVideoFormatDescriptionRef patchedFmt = NULL;
                if (CMVideoFormatDescriptionCreate(NULL, kCMVideoCodecType_H264, dims.width, dims.height, (__bridge CFDictionaryRef)exts, &patchedFmt) == noErr && patchedFmt) {
                    CFRelease(sink->_fmt);
                    sink->_fmt = patchedFmt;
                }
            }

            NSDictionary *dstAttrs = @{
                (__bridge NSString *)kCVPixelBufferPixelFormatTypeKey: @(kCVPixelFormatType_32BGRA),
                (__bridge NSString *)kCVPixelBufferIOSurfacePropertiesKey: @{},
            };
            VTDecompressionOutputCallbackRecord cbRec = { wd_vt_decode_cb, (__bridge void *)sink };
            OSStatus vst = VTDecompressionSessionCreate(
                NULL, sink->_fmt, NULL, (__bridge CFDictionaryRef)dstAttrs, &cbRec, &sink->_vt);
            if (vst != noErr || !sink->_vt) return -1;
            VTSessionSetProperty(sink->_vt, kVTDecompressionPropertyKey_RealTime, kCFBooleanTrue);
            VTSessionSetProperty(sink->_vt, kVTDecompressionPropertyKey_PixelTransferProperties,
                (__bridge CFDictionaryRef)@{
                    (__bridge NSString *)kVTPixelTransferPropertyKey_DestinationColorPrimaries: (__bridge NSString *)kCVImageBufferColorPrimaries_ITU_R_709_2,
                    (__bridge NSString *)kVTPixelTransferPropertyKey_DestinationTransferFunction: (__bridge NSString *)kCVImageBufferTransferFunction_sRGB,
                });
        }

        if (!sink->_vt || !sink->_fmt || avcc.length == 0) {
            return sink->_vt ? 0 : -1;
        }

        CMBlockBufferRef block = NULL;
        OSStatus bst = CMBlockBufferCreateWithMemoryBlock(
            NULL, (void *)avcc.bytes, avcc.length, kCFAllocatorNull, NULL, 0, avcc.length, 0, &block);
        if (bst != noErr || !block) return -1;

        CMSampleBufferRef sb = NULL;
        const size_t sampleSize = avcc.length;
        OSStatus sst = CMSampleBufferCreateReady(
            NULL, block, sink->_fmt, 1, 0, NULL, 1, &sampleSize, &sb);
        CFRelease(block);
        if (sst != noErr || !sb) return -1;

        if (sink->_decodedPix) {
            CVPixelBufferRelease(sink->_decodedPix);
            sink->_decodedPix = NULL;
        }

        VTDecodeInfoFlags infoOut = 0;
        OSStatus dst = VTDecompressionSessionDecodeFrame(sink->_vt, sb, 0, NULL, &infoOut);
        if (dst == noErr) {
            VTDecompressionSessionWaitForAsynchronousFrames(sink->_vt);
        }
        CFRelease(sb);
        if (out_dec_ms) *out_dec_ms = wd_now_ms() - t0;
        if (dst != noErr || !sink->_decodedPix) return -1;

        double t1 = wd_now_ms();
        CVPixelBufferRef pix = CVPixelBufferRetain(sink->_decodedPix);
        CALayer *layer = sink->_layer;
        if (layer) {
            WDH264DecoderSink *strongSink = sink;
            dispatch_async(dispatch_get_main_queue(), ^{
                IOSurfaceRef surf = CVPixelBufferGetIOSurface(pix);
                if (surf) {
                    CFTypeRef existingCS = IOSurfaceCopyValue(surf, kIOSurfaceColorSpace);
                    if (existingCS) {
                        CFRelease(existingCS);
                    } else {
                        CFDataRef icc = wd_srgb_icc_plist();
                        if (icc) {
                            IOSurfaceSetValue(surf, kIOSurfaceColorSpace, icc);
                        }
                    }
                    // Hold IOSurface use-count + CVPixelBuffer retain while displayed
                    // so VideoToolbox's pool never overwrites the live surface mid-scanout!
                    IOSurfaceIncrementUseCount(surf);
                    [CATransaction begin];
                    [CATransaction setDisableActions:YES];
                    if (layer.contents == (__bridge id)surf) {
                        layer.contents = nil;
                    }
                    layer.contents = (__bridge id)surf;
                    [CATransaction commit];
                    @synchronized(strongSink) {
                        if (strongSink->_presentedPix) {
                            IOSurfaceRef oldSurf = CVPixelBufferGetIOSurface(strongSink->_presentedPix);
                            if (oldSurf) {
                                IOSurfaceDecrementUseCount(oldSurf);
                            }
                            CVPixelBufferRelease(strongSink->_presentedPix);
                        }
                        strongSink->_presentedPix = CVPixelBufferRetain(pix);
                    }
                }
                CVPixelBufferRelease(pix);
            });
        } else {
            CVPixelBufferRelease(pix);
        }
        if (out_paint_ms) *out_paint_ms = wd_now_ms() - t1;
        return 0;
    }
}

void wd_h264sink_close(void *handle) {
    if (!handle) return;
    @autoreleasepool {
        WDH264DecoderSink *sink = (__bridge_transfer WDH264DecoderSink *)handle;
        [sink resetSession];
    }
}

// ---- H.264 Color Mapping Self-Test ----

@interface WDH264ColorTestCap : NSObject {
@public
    NSData *sps;
    NSData *pps;
    NSData *annexB;
}
@end

@implementation WDH264ColorTestCap
@end

static void wd_color_test_enc_cb(void *ref, void *src, OSStatus status, VTEncodeInfoFlags flags, CMSampleBufferRef sb) {
    WDH264ColorTestCap *out = (__bridge WDH264ColorTestCap *)ref;
    if (!out || status != noErr || !sb) return;
    CMFormatDescriptionRef fmt = CMSampleBufferGetFormatDescription(sb);
    const uint8_t *sps = NULL, *pps = NULL;
    size_t spsLen = 0, ppsLen = 0;
    if (fmt) {
        CMVideoFormatDescriptionGetH264ParameterSetAtIndex(fmt, 0, &sps, &spsLen, NULL, NULL);
        CMVideoFormatDescriptionGetH264ParameterSetAtIndex(fmt, 1, &pps, &ppsLen, NULL, NULL);
        if (sps && spsLen > 0) out->sps = [NSData dataWithBytes:sps length:spsLen];
        if (pps && ppsLen > 0) out->pps = [NSData dataWithBytes:pps length:ppsLen];
    }
    CMBlockBufferRef blk = CMSampleBufferGetDataBuffer(sb);
    size_t totalLen = 0;
    char *dataPtr = NULL;
    if (!blk || CMBlockBufferGetDataPointer(blk, 0, NULL, &totalLen, &dataPtr) != kCMBlockBufferNoErr || !dataPtr) return;

    NSMutableData *buf = [NSMutableData dataWithCapacity:totalLen + 128];
    static const uint8_t sc[4] = {0, 0, 0, 1};
    if (out->sps) { [buf appendBytes:sc length:4]; [buf appendData:out->sps]; }
    if (out->pps) { [buf appendBytes:sc length:4]; [buf appendData:out->pps]; }
    size_t off = 0;
    while (off + 4 <= totalLen) {
        uint32_t nl = ((uint32_t)(uint8_t)dataPtr[off] << 24) |
                      ((uint32_t)(uint8_t)dataPtr[off+1] << 16) |
                      ((uint32_t)(uint8_t)dataPtr[off+2] << 8) |
                      (uint32_t)(uint8_t)dataPtr[off+3];
        off += 4;
        if (nl == 0 || off + nl > totalLen) break;
        [buf appendBytes:sc length:4];
        [buf appendBytes:dataPtr + off length:nl];
        off += nl;
    }
    out->annexB = buf;
}

static int wd_encode_bars_and_verify(BOOL tagVUI, char *err_buf, size_t err_cap) {
    const int W = 256, H = 128;
    static const uint8_t bars[6][3] = {
        {0, 0, 0},
        {128, 128, 128},
        {255, 255, 255},
        {230, 50, 40},
        {52, 199, 89},
        {10, 132, 255},
    };

    WDH264ColorTestCap *cap = [[WDH264ColorTestCap alloc] init];
    VTCompressionSessionRef enc = NULL;
    NSDictionary *encSpec = @{ (__bridge NSString *)kVTVideoEncoderSpecification_EnableLowLatencyRateControl: @YES };
    OSStatus st = VTCompressionSessionCreate(NULL, W, H, kCMVideoCodecType_H264,
        (__bridge CFDictionaryRef)encSpec, NULL, NULL, wd_color_test_enc_cb, (__bridge void *)cap, &enc);
    if (st != noErr || !enc) {
        st = VTCompressionSessionCreate(NULL, W, H, kCMVideoCodecType_H264,
            NULL, NULL, NULL, wd_color_test_enc_cb, (__bridge void *)cap, &enc);
    }
    if (st != noErr || !enc) {
        if (err_buf && err_cap) snprintf(err_buf, err_cap, "VTCompressionSessionCreate failed (%d)", (int)st);
        return -1;
    }
    VTSessionSetProperty(enc, kVTCompressionPropertyKey_RealTime, kCFBooleanTrue);
    VTSessionSetProperty(enc, kVTCompressionPropertyKey_AllowFrameReordering, kCFBooleanFalse);
    if (tagVUI) {
        VTSessionSetProperty(enc, kVTCompressionPropertyKey_ColorPrimaries, kCVImageBufferColorPrimaries_ITU_R_709_2);
        VTSessionSetProperty(enc, kVTCompressionPropertyKey_TransferFunction, kCVImageBufferTransferFunction_sRGB);
        VTSessionSetProperty(enc, kVTCompressionPropertyKey_YCbCrMatrix, kCVImageBufferYCbCrMatrix_ITU_R_709_2);
    }
    int br = 20000000;
    CFNumberRef brNum = CFNumberCreate(NULL, kCFNumberIntType, &br);
    VTSessionSetProperty(enc, kVTCompressionPropertyKey_AverageBitRate, brNum);
    CFRelease(brNum);
    VTCompressionSessionPrepareToEncodeFrames(enc);

    CVPixelBufferRef inPB = NULL;
    OSStatus pbSt = CVPixelBufferCreate(NULL, W, H,
        tagVUI ? kCVPixelFormatType_32BGRA : kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange,
        (__bridge CFDictionaryRef)@{(__bridge NSString *)kCVPixelBufferIOSurfacePropertiesKey: @{}}, &inPB);
    if (pbSt != noErr || !inPB) {
        VTCompressionSessionInvalidate(enc); CFRelease(enc);
        if (err_buf && err_cap) snprintf(err_buf, err_cap, "CVPixelBufferCreate failed (%d)", (int)pbSt);
        return -1;
    }
    if (tagVUI) {
        CGColorSpaceRef srgb = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
        if (srgb) {
            CVBufferSetAttachment(inPB, kCVImageBufferCGColorSpaceKey, srgb, kCVAttachmentMode_ShouldPropagate);
            CGColorSpaceRelease(srgb);
        }
        CVBufferSetAttachment(inPB, kCVImageBufferColorPrimariesKey, kCVImageBufferColorPrimaries_ITU_R_709_2, kCVAttachmentMode_ShouldPropagate);
        CVBufferSetAttachment(inPB, kCVImageBufferTransferFunctionKey, kCVImageBufferTransferFunction_sRGB, kCVAttachmentMode_ShouldPropagate);
        CVPixelBufferLockBaseAddress(inPB, 0);
        uint8_t *base = (uint8_t *)CVPixelBufferGetBaseAddress(inPB);
        size_t stride = CVPixelBufferGetBytesPerRow(inPB);
        for (int y = 0; y < H; y++) {
            uint8_t *row = base + y * stride;
            for (int x = 0; x < W; x++) {
                int b = (x * 6) / W;
                row[x*4+0] = bars[b][2];
                row[x*4+1] = bars[b][1];
                row[x*4+2] = bars[b][0];
                row[x*4+3] = 255;
            }
        }
        CVPixelBufferUnlockBaseAddress(inPB, 0);
    } else {
        // Fill exact Windows-style BT.709 video-range NV12 without VUI tags so we
        // verify wd_h264sink_decode's missing-VUI fallback avoids BT.601 / 1.96 drift!
        CVPixelBufferLockBaseAddress(inPB, 0);
        uint8_t *yp = (uint8_t *)CVPixelBufferGetBaseAddressOfPlane(inPB, 0);
        size_t ys = CVPixelBufferGetBytesPerRowOfPlane(inPB, 0);
        uint8_t *uvp = (uint8_t *)CVPixelBufferGetBaseAddressOfPlane(inPB, 1);
        size_t uvs = CVPixelBufferGetBytesPerRowOfPlane(inPB, 1);
        for (int y = 0; y < H; y++) {
            uint8_t *yRow = yp + y * ys;
            uint8_t *uvRow = uvp + (y / 2) * uvs;
            for (int x = 0; x < W; x++) {
                int b = (x * 6) / W;
                double rf = bars[b][0] / 255.0, gf = bars[b][1] / 255.0, bf = bars[b][2] / 255.0;
                yRow[x] = (uint8_t)lround(16.0 + 219.0 * (0.2126 * rf + 0.7152 * gf + 0.0722 * bf));
                if ((y & 1) == 0 && (x & 1) == 0) {
                    uvRow[x]     = (uint8_t)lround(128.0 + 224.0 * (-0.114572 * rf - 0.385428 * gf + 0.5 * bf));
                    uvRow[x + 1] = (uint8_t)lround(128.0 + 224.0 * (0.5 * rf - 0.454153 * gf - 0.045847 * bf));
                }
            }
        }
        CVPixelBufferUnlockBaseAddress(inPB, 0);
    }

    VTCompressionSessionEncodeFrame(enc, inPB, CMTimeMake(0, 60), CMTimeMake(1, 60),
        (__bridge CFDictionaryRef)@{(__bridge NSString *)kVTEncodeFrameOptionKey_ForceKeyFrame: @YES}, NULL, NULL);
    VTCompressionSessionCompleteFrames(enc, kCMTimeInvalid);
    CVPixelBufferRelease(inPB);
    VTCompressionSessionInvalidate(enc);
    CFRelease(enc);

    if (!cap->annexB || cap->annexB.length == 0) {
        if (err_buf && err_cap) snprintf(err_buf, err_cap, "encoder produced empty Annex-B frame");
        return -1;
    }

    void *sinkHandle = wd_h264sink_create(NULL);
    double decMs = 0, paintMs = 0;
    int rc = wd_h264sink_decode(sinkHandle, (const uint8_t *)cap->annexB.bytes, (int)cap->annexB.length, &decMs, &paintMs);
    if (rc != 0) {
        wd_h264sink_close(sinkHandle);
        if (err_buf && err_cap) snprintf(err_buf, err_cap, "wd_h264sink_decode failed (tagVUI=%d)", tagVUI ? 1 : 0);
        return -1;
    }

    WDH264DecoderSink *sink = (__bridge WDH264DecoderSink *)sinkHandle;
    CVPixelBufferRef decPB = sink->_decodedPix;
    if (!decPB || CVPixelBufferGetPixelFormatType(decPB) != kCVPixelFormatType_32BGRA) {
        wd_h264sink_close(sinkHandle);
        if (err_buf && err_cap) snprintf(err_buf, err_cap, "decoded pixel buffer missing or not 32BGRA");
        return -1;
    }

    int fail = 0;
    CVPixelBufferLockBaseAddress(decPB, kCVPixelBufferLock_ReadOnly);
    uint8_t *dp = (uint8_t *)CVPixelBufferGetBaseAddress(decPB);
    size_t ds = CVPixelBufferGetBytesPerRow(decPB);
    for (int b = 0; b < 6; b++) {
        int cx = (b * W) / 6 + W / 12;
        uint8_t *px = dp + (H / 2) * ds + cx * 4;
        int dr = abs((int)px[2] - (int)bars[b][0]);
        int dg = abs((int)px[1] - (int)bars[b][1]);
        int db = abs((int)px[0] - (int)bars[b][2]);
        int limit = (b == 1) ? 2 : 4;
        if (dr > limit || dg > limit || db > limit) {
            if (err_buf && err_cap) {
                snprintf(err_buf, err_cap, "bar %d color drift (tagVUI=%d): got RGB(%d,%d,%d) want RGB(%d,%d,%d)",
                    b, tagVUI ? 1 : 0, px[2], px[1], px[0], bars[b][0], bars[b][1], bars[b][2]);
            }
            fail = -1;
            break;
        }
    }
    CVPixelBufferUnlockBaseAddress(decPB, kCVPixelBufferLock_ReadOnly);
    wd_h264sink_close(sinkHandle);
    return fail;
}

int wd_mac_selftest_h264_color(char *err_buf, size_t err_cap) {
    @autoreleasepool {
        if (wd_encode_bars_and_verify(YES, err_buf, err_cap) != 0) {
            return -1;
        }
        if (wd_encode_bars_and_verify(NO, err_buf, err_cap) != 0) {
            return -1;
        }
        return 0;
    }
}
