//go:build darwin

package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	darwinHandlerAppName = "AgySwapHandler.app"
	darwinLSRegisterPath = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
)

func validateDarwinHandlerBinPath(binPath string) error {
	if strings.TrimSpace(binPath) == "" {
		return fmt.Errorf("click handler binary path is empty")
	}
	if strings.ContainsAny(binPath, "\r\n\x00") {
		return fmt.Errorf("click handler binary path contains forbidden control characters")
	}
	return nil
}

func darwinHandlerObjCSource(binPath string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(binPath)
	return darwinHandlerObjCDebugPrelude() + darwinHandlerObjCAppendHelper() + darwinHandlerObjCDelegateSource(escaped)
}

func darwinHandlerObjCDebugPrelude() string {
	return `#import <Cocoa/Cocoa.h>
#include <fcntl.h>
#include <sys/stat.h>
#include <unistd.h>

static BOOL agyClickDebugDisabled(void) {
    NSDictionary<NSString *, NSString *> *env = [[NSProcessInfo processInfo] environment];
    NSString *trace = [[env objectForKey:@"AGY_SWAP_TRACE"] stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
    if ([trace isEqualToString:@"0"]) {
        return YES;
    }
    NSString *dbg = [[env objectForKey:@"AGY_SWAP_CLICK_DEBUG"] lowercaseString];
    if (dbg == nil) {
        return YES;
    }
    dbg = [dbg stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
    if ([dbg isEqualToString:@"1"] || [dbg isEqualToString:@"true"] || [dbg isEqualToString:@"yes"] || [dbg isEqualToString:@"on"] || [dbg isEqualToString:@"verbose"] || [dbg isEqualToString:@"2"]) {
        return NO;
    }
    return YES;
}

static NSString *agyClickDebugLogPath(void) {
    NSDictionary<NSString *, NSString *> *env = [[NSProcessInfo processInfo] environment];
    NSString *swapDir = [[env objectForKey:@"AGY_SWAP_DIR"] stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
    if (swapDir.length == 0) {
        swapDir = [NSHomeDirectory() stringByAppendingPathComponent:@".gemini/agy-swap"];
    }
    return [swapDir stringByAppendingPathComponent:@"journals/click-debug.jsonl"];
}

static NSString *agyScrubText(NSString *raw, NSUInteger maxLen) {
    if (raw.length == 0) {
        return @"";
    }
    NSMutableString *clean = [NSMutableString stringWithCapacity:MIN(raw.length, maxLen)];
    for (NSUInteger i = 0; i < raw.length && clean.length < maxLen * 2; i++) {
        unichar ch = [raw characterAtIndex:i];
        if (ch == '\r' || ch == '\n' || ch == '\t') {
            [clean appendString:@" "];
        } else if (ch >= 0x20 && ch != 0x7f) {
            [clean appendFormat:@"%C", ch];
        }
    }
    NSRegularExpression *sigRE = [NSRegularExpression regularExpressionWithPattern:@"([?&](?:n|sig)=)([^&#\\s]+)" options:NSRegularExpressionCaseInsensitive error:nil];
    if (sigRE != nil) {
        NSArray<NSTextCheckingResult *> *matches = [sigRE matchesInString:clean options:0 range:NSMakeRange(0, clean.length)];
        for (NSInteger idx = (NSInteger)matches.count - 1; idx >= 0; idx--) {
            NSTextCheckingResult *m = matches[(NSUInteger)idx];
            if (m.numberOfRanges >= 3) {
                NSRange valRange = [m rangeAtIndex:2];
                NSString *val = [clean substringWithRange:valRange];
                if (![val hasPrefix:@"[redacted:"]) {
                    [clean replaceCharactersInRange:valRange withString:[NSString stringWithFormat:@"[redacted:%lu]", (unsigned long)valRange.length]];
                }
            }
        }
    }
    NSString *trimmed = [clean stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceCharacterSet]];
    if (trimmed.length > maxLen) {
        return [trimmed substringToIndex:maxLen];
    }
    return trimmed;
}
`
}

func darwinHandlerObjCAppendHelper() string {
	return `
static void agyAppendClickDebug(NSString *event, NSString *outcome, NSString *reason, NSDictionary *data) {
    if (agyClickDebugDisabled()) {
        return;
    }
    NSString *logPath = agyClickDebugLogPath();
    if (logPath.length == 0) {
        return;
    }
    NSString *dirPath = [logPath stringByDeletingLastPathComponent];
    [[NSFileManager defaultManager] createDirectoryAtPath:dirPath
                              withIntermediateDirectories:YES
                                               attributes:@{NSFilePosixPermissions: @(0700)}
                                                    error:nil];

    NSISO8601DateFormatter *fmt = [[NSISO8601DateFormatter alloc] init];
    fmt.formatOptions = NSISO8601DateFormatWithInternetDateTime | NSISO8601DateFormatWithFractionalSeconds;
    NSString *at = [fmt stringFromDate:[NSDate date]];

    NSMutableDictionary *payload = [NSMutableDictionary dictionaryWithObjectsAndKeys:
        @1, @"schema",
        at ?: @"", @"at",
        @(getpid()), @"pid",
        @"handler", @"component",
        event ?: @"", @"event",
        nil];
    if (outcome.length > 0) {
        payload[@"outcome"] = outcome;
    }
    if (reason.length > 0) {
        payload[@"reason"] = agyScrubText(reason, 256);
    }
    if (data.count > 0) {
        payload[@"data"] = data;
    }

    NSError *jsonErr = nil;
    NSData *jsonData = [NSJSONSerialization dataWithJSONObject:payload options:0 error:&jsonErr];
    if (jsonErr != nil || jsonData.length == 0) {
        return;
    }
    NSMutableData *line = [NSMutableData dataWithData:jsonData];
    [line appendBytes:"\n" length:1];

    const char *cPath = [logPath fileSystemRepresentation];
    struct stat st;
    if (stat(cPath, &st) == 0 && st.st_size + (off_t)line.length > (off_t)(2 * 1024 * 1024)) {
        NSString *bakPath = [logPath stringByAppendingString:@".1"];
        unlink([bakPath fileSystemRepresentation]);
        rename(cPath, [bakPath fileSystemRepresentation]);
    }
    int fd = open(cPath, O_WRONLY | O_CREAT | O_APPEND, 0600);
    if (fd >= 0) {
        (void)write(fd, line.bytes, line.length);
        close(fd);
    }
}
`
}

func darwinHandlerObjCDelegateSource(escaped string) string {
	return `
@interface AgyURLDelegate : NSObject <NSApplicationDelegate>
@property (nonatomic, assign) BOOL handledEvent;
@end

@implementation AgyURLDelegate
- (void)applicationWillFinishLaunching:(NSNotification *)notification {
    [[NSAppleEventManager sharedAppleEventManager]
        setEventHandler:self
            andSelector:@selector(handleGetURLEvent:withReplyEvent:)
          forEventClass:kInternetEventClass
             andEventID:kAEGetURL];
}

- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(1500 * NSEC_PER_MSEC)),
                   dispatch_get_main_queue(), ^{
        if (!self.handledEvent) {
            agyAppendClickDebug(@"timeout", @"timeout", @"no_get_url_apple_event_within_1500ms", @{});
        }
        [NSApp terminate:nil];
    });
}
` + darwinHandlerObjCEventMethod(escaped) + `
@end

int main(int argc, const char *argv[]) {
    @autoreleasepool {
        NSApplication *app = [NSApplication sharedApplication];
        AgyURLDelegate *del = [[AgyURLDelegate alloc] init];
        app.delegate = del;
        [app run];
    }
    return 0;
}
`
}

func darwinHandlerObjCEventMethod(escaped string) string {
	return `
- (void)handleGetURLEvent:(NSAppleEventDescriptor *)event withReplyEvent:(NSAppleEventDescriptor *)reply {
    self.handledEvent = YES;
    NSString *urlStr = [[event paramDescriptorForKeyword:keyDirectObject] stringValue];
    BOOL lenOK = (urlStr.length > 0 && urlStr.length <= 512);
    BOOL schemeOK = [urlStr hasPrefix:@"agy-swap://"];
    NSString *redacted = agyScrubText(urlStr ?: @"", 256);
    NSString *binPath = @"` + escaped + `";

    agyAppendClickDebug(@"get_url", (lenOK && schemeOK) ? @"ok" : @"rejected", @"", @{
        @"url_redacted": redacted ?: @"",
        @"url_len": @(urlStr.length),
        @"scheme_ok": @(schemeOK),
        @"bin_path": binPath ?: @"",
    });

    if (lenOK && schemeOK) {
        NSTask *task = [[NSTask alloc] init];
        task.executableURL = [NSURL fileURLWithPath:binPath];
        task.arguments = @[@"_open-url", @"--", urlStr];
        task.standardInput = [NSFileHandle fileHandleWithNullDevice];
        task.standardOutput = [NSFileHandle fileHandleWithNullDevice];

        NSPipe *errPipe = [NSPipe pipe];
        task.standardError = errPipe;
        NSFileHandle *errRead = [errPipe fileHandleForReading];
        NSMutableData *errBuf = [NSMutableData data];
        NSLock *errLock = [[NSLock alloc] init];
        errRead.readabilityHandler = ^(NSFileHandle *fh) {
            NSData *chunk = [fh availableData];
            if (chunk.length == 0) {
                fh.readabilityHandler = nil;
                return;
            }
            [errLock lock];
            if (errBuf.length < 2048) {
                NSUInteger take = MIN(chunk.length, 2048 - errBuf.length);
                [errBuf appendBytes:chunk.bytes length:take];
            }
            [errLock unlock];
        };

        NSError *err = nil;
        BOOL launched = [task launchAndReturnError:&err];
        [[errPipe fileHandleForWriting] closeFile];
        int exitCode = -1;
        if (launched) {
            [task waitUntilExit];
            exitCode = task.terminationStatus;
        }
        errRead.readabilityHandler = nil;
        NSData *rem = nil;
        @try {
            rem = [errRead readDataToEndOfFile];
        } @catch (NSException *ignored) {
            rem = nil;
        }
        [errRead closeFile];
        [errLock lock];
        if (rem.length > 0 && errBuf.length < 2048) {
            NSUInteger take = MIN(rem.length, 2048 - errBuf.length);
            [errBuf appendBytes:rem.bytes length:take];
        }
        NSString *stderrText = [[NSString alloc] initWithData:errBuf encoding:NSUTF8StringEncoding] ?: @"";
        [errLock unlock];

        NSString *errPreview = agyScrubText(stderrText, 512);
        NSString *launchErr = err ? agyScrubText(err.localizedDescription ?: @"", 256) : @"";
        NSString *outcome = (launched && exitCode == 0) ? @"ok" : @"error";
        NSMutableDictionary *doneData = [NSMutableDictionary dictionaryWithObjectsAndKeys:
            @(exitCode), @"exit_code",
            @(launched), @"launched",
            nil];
        if (launchErr.length > 0) {
            doneData[@"launch_err"] = launchErr;
        }
        if (errPreview.length > 0) {
            doneData[@"stderr_preview"] = errPreview;
        }
        agyAppendClickDebug(@"exec_done", outcome, launchErr, doneData);
    } else {
        agyAppendClickDebug(@"url_rejected", @"rejected", lenOK ? @"invalid_scheme" : @"invalid_length", @{
            @"url_len": @(urlStr.length),
            @"url_redacted": redacted ?: @"",
        });
    }
    [NSApp terminate:nil];
}`
}

func darwinHandlerBundlePath() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("AGY_SWAP_HANDLER_APP_DIR")); custom != "" {
		return filepath.Join(custom, darwinHandlerAppName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, "Applications", darwinHandlerAppName), nil
}

func installClickHandlerOS(binPath string) (ClickHandlerInfo, error) {
	if err := validateDarwinHandlerBinPath(binPath); err != nil {
		return ClickHandlerInfo{}, err
	}
	appPath, err := darwinHandlerBundlePath()
	if err != nil {
		return ClickHandlerInfo{}, err
	}
	contentsDir := filepath.Join(appPath, "Contents")
	macOSDir := filepath.Join(contentsDir, "MacOS")
	execPath := filepath.Join(macOSDir, "AgySwapHandler")
	plistPath := filepath.Join(contentsDir, "Info.plist")

	if err := os.MkdirAll(macOSDir, 0o755); err != nil {
		return ClickHandlerInfo{}, fmt.Errorf("create app bundle directories: %w", err)
	}

	clangPath, clangErr := exec.LookPath("clang")
	if clangErr != nil || clangPath == "" {
		return installAppleScriptHandlerFallback(appPath, plistPath, binPath, clangErr)
	}
	if compErr := compileCocoaHandlerBinary(clangPath, execPath, binPath); compErr != nil {
		// On fresh macOS machines /usr/bin/clang is an Xcode CLT shim that fails
		// without CLT installed; fall back to osacompile automatically.
		if info, osaErr := installAppleScriptHandlerFallback(appPath, plistPath, binPath, compErr); osaErr == nil {
			return info, nil
		}
		return ClickHandlerInfo{}, compErr
	}
	if err := os.WriteFile(plistPath, []byte(darwinHandlerInfoPlistForExecutable("AgySwapHandler")), 0o644); err != nil {
		return ClickHandlerInfo{}, fmt.Errorf("write Info.plist: %w", err)
	}
	if err := finalizeDarwinHandlerBundle(appPath); err != nil {
		return ClickHandlerInfo{}, err
	}
	return ClickHandlerInfo{
		Supported: true,
		Installed: true,
		Method:    "cocoa-objc",
		Path:      appPath,
		Detail:    darwinHandlerBundleID,
	}, nil
}

func compileCocoaHandlerBinary(clangPath, execPath, binPath string) error {
	tmpSrcDir, err := os.MkdirTemp("", "agy-swap-handler-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpSrcDir) }()
	srcPath := filepath.Join(tmpSrcDir, "main.m")
	if err := os.WriteFile(srcPath, []byte(darwinHandlerObjCSource(binPath)), 0o600); err != nil {
		return err
	}
	out, compErr := exec.Command(clangPath, "-fobjc-arc", "-O2", "-framework", "Cocoa", "-o", execPath, srcPath).CombinedOutput()
	if compErr != nil {
		return fmt.Errorf("compile Cocoa handler: %w: %s", compErr, strings.TrimSpace(string(out)))
	}
	return nil
}

func finalizeDarwinHandlerBundle(appPath string) error {
	if codesignPath, err := exec.LookPath("codesign"); err == nil && codesignPath != "" {
		if out, signErr := exec.Command(codesignPath, "--force", "--sign", "-", appPath).CombinedOutput(); signErr != nil {
			return fmt.Errorf("codesign handler: %w: %s", signErr, strings.TrimSpace(string(out)))
		}
	}
	if os.Getenv("AGY_SWAP_SKIP_LSREGISTER") != "1" {
		if _, err := os.Stat(darwinLSRegisterPath); err == nil {
			if out, regErr := exec.Command(darwinLSRegisterPath, "-f", appPath).CombinedOutput(); regErr != nil {
				return fmt.Errorf("lsregister handler: %w: %s", regErr, strings.TrimSpace(string(out)))
			}
		}
	}
	return nil
}

func darwinAppleScriptHandlerSource(binPath string) string {
	escapedBin := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(binPath)
	return fmt.Sprintf(
		"on open location this_URL\n"+
			"\tif (length of this_URL) > 0 and (length of this_URL) <= 512 and this_URL starts with \"agy-swap://\" then\n"+
			"\t\tdo shell script quoted form of \"%s\" & \" _open-url -- \" & quoted form of this_URL\n"+
			"\tend if\n"+
			"end open location\n",
		escapedBin,
	)
}

func installAppleScriptHandlerFallback(appPath, plistPath, binPath string, clangErr error) (ClickHandlerInfo, error) {
	if err := validateDarwinHandlerBinPath(binPath); err != nil {
		return ClickHandlerInfo{}, err
	}
	osacompilePath, osaErr := exec.LookPath("osacompile")
	if osaErr != nil || osacompilePath == "" {
		return ClickHandlerInfo{}, fmt.Errorf("neither clang nor osacompile is available (%w)", clangErr)
	}
	tmpSrcDir, err := os.MkdirTemp("", "agy-swap-handler-osa-*")
	if err != nil {
		return ClickHandlerInfo{}, err
	}
	defer func() { _ = os.RemoveAll(tmpSrcDir) }()
	// Fall back to osacompile applet if Xcode/CLT clang is unavailable.
	script := darwinAppleScriptHandlerSource(binPath)
	scpt := filepath.Join(tmpSrcDir, "handler.applescript")
	if err := os.WriteFile(scpt, []byte(script), 0o600); err != nil {
		return ClickHandlerInfo{}, err
	}
	if out, compErr := exec.Command(osacompilePath, "-o", appPath, scpt).CombinedOutput(); compErr != nil {
		return ClickHandlerInfo{}, fmt.Errorf("osacompile handler: %w: %s", compErr, strings.TrimSpace(string(out)))
	}
	if err := os.WriteFile(plistPath, []byte(darwinHandlerInfoPlistForExecutable("applet")), 0o644); err != nil {
		return ClickHandlerInfo{}, err
	}
	if err := finalizeDarwinHandlerBundle(appPath); err != nil {
		return ClickHandlerInfo{}, err
	}
	return ClickHandlerInfo{
		Supported: true,
		Installed: true,
		Method:    "osacompile",
		Path:      appPath,
		Detail:    darwinHandlerBundleID,
	}, nil
}

func uninstallClickHandlerOS() error {
	appPath, err := darwinHandlerBundlePath()
	if err != nil {
		return err
	}
	if os.Getenv("AGY_SWAP_SKIP_LSREGISTER") != "1" {
		if _, statErr := os.Stat(darwinLSRegisterPath); statErr == nil {
			_ = exec.Command(darwinLSRegisterPath, "-u", appPath).Run() // best-effort LaunchServices unregister before removing bundle
		}
	}
	err = os.RemoveAll(appPath)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func inspectClickHandlerOS() ClickHandlerInfo {
	appPath, err := darwinHandlerBundlePath()
	if err != nil {
		return ClickHandlerInfo{Supported: true, Method: "cocoa-objc", Detail: err.Error()}
	}
	info := ClickHandlerInfo{
		Supported: true,
		Method:    "cocoa-objc",
		Path:      appPath,
		Detail:    darwinHandlerBundleID,
	}
	plistPath := filepath.Join(appPath, "Contents", "Info.plist")
	execPath := filepath.Join(appPath, "Contents", "MacOS", "AgySwapHandler")
	plistData, err := os.ReadFile(plistPath)
	if err != nil {
		return info
	}
	if !strings.Contains(string(plistData), "<string>agy-swap</string>") {
		return info
	}
	if fi, statErr := os.Stat(execPath); statErr == nil && !fi.IsDir() {
		info.Installed = true
		return info
	}
	if entries, dirErr := os.ReadDir(filepath.Join(appPath, "Contents", "MacOS")); dirErr == nil && len(entries) > 0 {
		info.Method = "osacompile"
		info.Installed = true
	}
	return info
}
