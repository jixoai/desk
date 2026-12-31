// fde2e desk-engine.app：持有 macOS TCC 权限的责任进程。
//
// 职责：
//   1. 作为 LaunchServices 启动的 .app 运行，让屏幕录制/辅助功能权限归因到
//      dev.fde2e.engine，而不是终端或 node；
//   2. 以子进程方式拉起 relay-engine（采集/编码内核），并转发 ready/退出状态；
//   3. 在 0600 的 Unix socket 上提供控制接口：
//      status / permissions / request / ensure / stop / quit。
//
// 应用层（fde2e desk.app）与 agent 都不直接持有引擎子进程；它们只和本进程说话。
// 这样引擎/权限可以在授权后随时重启 desk-engine.app，而 agent 与 RTC 桥保持不动。

#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>
#import <CoreGraphics/CoreGraphics.h>
#import <ApplicationServices/ApplicationServices.h>
#import <IOKit/hidsystem/IOHIDLib.h>
#import <Security/Security.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <sys/stat.h>
#include <unistd.h>
#include <signal.h>
#include <stdio.h>
#include <fcntl.h>
#include <string.h>

static NSString *gSocketPath = nil;
static NSString *gStateDir = nil;
static NSString *gEnginePath = nil;
static NSString *gViewerDir = nil;
static NSString *gLogPath = nil;
static NSString *gTokenFile = nil;
static NSString *gBindHost = @"127.0.0.1";
static NSString *gBackendName = nil;
static int gPort = 0;  // 0 = idle（只提供权限/控制口，等 ensure 再起引擎）
static int gFps = 60;
static long gBitrateMin = 1000000, gBitrateStart = 8000000, gBitrateMax = 40000000;
static NSMutableArray<NSString *> *gCodecs = nil;
static NSString *gEncoder = nil;
static NSString *gAudioOutput = nil;
static BOOL gAudioAttached = NO;
static BOOL gConfigured = NO;

static NSTask *gTask = nil;
static int gListenFd = -1;
static int gLogFd = -1;
static BOOL gReady = NO;
static NSString *gLastError = nil;
static NSString *gLastLog = @"";
static dispatch_source_t gHeartbeat = nil;
static BOOL gStopping = NO;

static NSString *bundlePath(void);
static NSDictionary *permissionSnapshot(void);
static NSDictionary *engineStatus(void);

static void logLine(NSString *line) {
  if (line == nil) return;
  NSString *stamped = [NSString stringWithFormat:@"[desk-engine] %@\n", line];
  const char *bytes = stamped.UTF8String;
  if (gLogFd >= 0) write(gLogFd, bytes, strlen(bytes));
  else fputs(bytes, stderr);
}

static NSDictionary *permissionSnapshot(void) {
  return @{
    @"screenRecording": @(CGPreflightScreenCaptureAccess() ? YES : NO),
    @"accessibility": @(AXIsProcessTrusted() ? YES : NO),
    @"inputMonitoring": @((long)IOHIDCheckAccess(kIOHIDRequestTypeListenEvent)),
  };
}

static void requestAccessibilityPrompt(void) {
  // 与 fde2e-desk 的 Rust 探针同源：键必须用系统常量、回调不能为 NULL。
  CFStringRef keys[] = { kAXTrustedCheckOptionPrompt };
  CFBooleanRef values[] = { kCFBooleanTrue };
  CFDictionaryRef options = CFDictionaryCreate(kCFAllocatorDefault, (const void **)keys, (const void **)values, 1,
                                                &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
  if (options != NULL) {
    AXIsProcessTrustedWithOptions(options);
    CFRelease(options);
  }
}

static void requestPermission(NSString *kind) {
  if ([kind isEqualToString:@"screen"]) CGRequestScreenCaptureAccess();
  else if ([kind isEqualToString:@"accessibility"]) requestAccessibilityPrompt();
  else if ([kind isEqualToString:@"input"]) IOHIDRequestAccess(kIOHIDRequestTypeListenEvent);
}

static NSString *engineVersionFromPath(NSString *path) {
  NSString *name = path.lastPathComponent;
  if ([name hasPrefix:@"relay-engine-"]) return [name substringFromIndex:strlen("relay-engine-")];
  return @"";
}

static void writePrivateJson(NSString *path, NSDictionary *payload) {
  NSData *data = [NSJSONSerialization dataWithJSONObject:payload options:NSJSONWritingPrettyPrinted error:nil];
  if (data == nil) return;
  [data writeToFile:path atomically:YES];
  chmod(path.UTF8String, 0600);
}

static void writeRuntimeFiles(void) {
  if (gStateDir.length == 0) return;
  [[NSFileManager defaultManager] createDirectoryAtPath:gStateDir withIntermediateDirectories:YES attributes:@{ NSFilePosixPermissions: @(0700) } error:nil];
  NSDictionary *perms = permissionSnapshot();
  NSMutableDictionary *permDoc = [perms mutableCopy];
  permDoc[@"bundlePath"] = bundlePath();
  permDoc[@"pid"] = @(getpid());
  permDoc[@"updatedAt"] = @([[NSDate date] timeIntervalSince1970]);
  writePrivateJson([gStateDir stringByAppendingPathComponent:@"engine-permissions.json"], permDoc);
  NSMutableDictionary *status = [engineStatus() mutableCopy];
  status[@"engineVersion"] = engineVersionFromPath(gEnginePath);
  status[@"permissions"] = perms;
  status[@"updatedAt"] = @([[NSDate date] timeIntervalSince1970]);
  writePrivateJson([gStateDir stringByAppendingPathComponent:@"engine-status.json"], status);
}

static void startHeartbeat(void) {
  if (gHeartbeat != nil || gStateDir.length == 0) return;
  gHeartbeat = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, dispatch_get_global_queue(QOS_CLASS_UTILITY, 0));
  dispatch_source_set_timer(gHeartbeat, dispatch_time(DISPATCH_TIME_NOW, 0), 1ull * NSEC_PER_SEC, 200ull * NSEC_PER_MSEC);
  dispatch_source_set_event_handler(gHeartbeat, ^{ writeRuntimeFiles(); });
  dispatch_resume(gHeartbeat);
}

static NSString *bundlePath(void) {
  NSString *exe = NSBundle.mainBundle.executablePath;
  if (exe == nil) return @"";
  // <App>.app/Contents/MacOS/desk-engine -> <App>.app
  NSString *contents = exe.stringByDeletingLastPathComponent;
  NSString *middle = [contents stringByDeletingLastPathComponent];
  NSString *app = [middle stringByDeletingLastPathComponent];
  return app ?: @"";
}

static NSString *findEngineInBundle(void) {
  NSString *macos = [[bundlePath() stringByAppendingPathComponent:@"Contents"] stringByAppendingPathComponent:@"MacOS"];
  NSFileManager *fm = NSFileManager.defaultManager;
  NSArray<NSString *> *entries = [fm contentsOfDirectoryAtPath:macos error:nil];
  NSString *best = nil, *bestVer = nil;
  for (NSString *name in entries) {
    if (![name hasPrefix:@"relay-engine-"]) continue;
    NSString *candidate = [macos stringByAppendingPathComponent:name];
    if (![fm isExecutableFileAtPath:candidate]) continue;
    NSString *ver = [name substringFromIndex:strlen("relay-engine-")];
    if (best == nil || [ver compare:bestVer options:NSNumericSearch] == NSOrderedDescending) {
      best = candidate; bestVer = ver;
    }
  }
  return best;
}

static NSString *tokenPath(void) {
  if (gTokenFile.length > 0) return gTokenFile;
  NSString *env = NSProcessInfo.processInfo.environment[@"DESK_ENGINE_TOKEN_FILE"];
  if (env.length > 0) { gTokenFile = env; return env; }
  gTokenFile = [NSHomeDirectory() stringByAppendingPathComponent:@".local/state/fde2e-desk/engine.token"];
  return gTokenFile;
}

static BOOL writeEngineToken(void) {
  // relay-engine 只接受 64 位小写十六进制 token，且文件必须是当前用户 0600。
  NSString *path = tokenPath();
  NSString *dir = path.stringByDeletingLastPathComponent;
  [[NSFileManager defaultManager] createDirectoryAtPath:dir withIntermediateDirectories:YES attributes:@{ NSFilePosixPermissions: @(0700) } error:nil];
  uint8_t bytes[32];
  if (SecRandomCopyBytes(kSecRandomDefault, sizeof(bytes), bytes) != errSecSuccess) return NO;
  NSMutableString *hex = [NSMutableString stringWithCapacity:64];
  for (int i = 0; i < 32; i++) [hex appendFormat:@"%02x", bytes[i]];
  if (![hex writeToFile:path atomically:YES encoding:NSUTF8StringEncoding error:nil]) return NO;
  chmod(path.UTF8String, 0600);
  return YES;
}

static BOOL sendStopToEngine(void) {
  if (gTask == nil) { gReady = NO; return YES; }
  if (gTask.isRunning) {
    [gTask terminate];
    NSDate *deadline = [NSDate dateWithTimeIntervalSinceNow:3.0];
    while (gTask.isRunning && deadline.timeIntervalSinceNow > 0) usleep(50 * 1000);
    if (gTask.isRunning) {
      kill(gTask.processIdentifier, SIGKILL);
      usleep(100 * 1000);
    }
  }
  gTask = nil;
  gReady = NO;
  return YES;
}

static NSArray<NSString *> *engineArguments(void) {
  NSMutableArray<NSString *> *args = [NSMutableArray array];
  [args addObjectsFromArray:@[@"--bind", gBindHost, @"--port", [NSString stringWithFormat:@"%d", gPort],
                              @"--fps", [NSString stringWithFormat:@"%d", gFps],
                              @"--bitrate-min", [NSString stringWithFormat:@"%ld", gBitrateMin],
                              @"--bitrate-start", [NSString stringWithFormat:@"%ld", gBitrateStart],
                              @"--bitrate-max", [NSString stringWithFormat:@"%ld", gBitrateMax]]];
  if (gBackendName.length > 0) [args addObjectsFromArray:@[@"--backend", gBackendName]];
  if (gEncoder.length > 0) [args addObjectsFromArray:@[@"--encoder", gEncoder]];
  for (NSString *codec in gCodecs) [args addObjectsFromArray:@[@"--codec", codec]];
  if (gAudioOutput.length > 0) [args addObjectsFromArray:@[@"--audio-output", gAudioOutput]];
  if (gAudioAttached) [args addObject:@"--audio-attached"];
  if (gTokenFile.length > 0) [args addObjectsFromArray:@[@"--token-file", gTokenFile]];
  if (gViewerDir.length > 0) [args addObjectsFromArray:@[@"--viewer-dir", gViewerDir]];
  return args;
}

static BOOL spawnEngine(void) {
  if (!gConfigured || gPort <= 0) {
    gLastError = @"engine not configured (ensure not called)";
    return NO;
  }
  if (gEnginePath.length == 0 || ![[NSFileManager defaultManager] isExecutableFileAtPath:gEnginePath]) {
    gLastError = [NSString stringWithFormat:@"relay-engine not found: %@", gEnginePath ?: @"(unset)"];
    logLine(gLastError);
    return NO;
  }
  if (!writeEngineToken()) {
    gLastError = @"failed to write engine token file";
    logLine(gLastError);
    return NO;
  }
  gLastError = nil;
  gReady = NO;
  NSTask *task = [[NSTask alloc] init];
  task.launchPath = gEnginePath;
  task.arguments = engineArguments();
  task.environment = [NSDictionary dictionaryWithDictionary:NSProcessInfo.processInfo.environment];
  NSPipe *outPipe = [NSPipe pipe];
  task.standardOutput = outPipe;
  task.standardError = outPipe;
  task.standardInput = [NSFileHandle fileHandleWithNullDevice];
  gTask = task;

  int readFd = outPipe.fileHandleForReading.fileDescriptor;
  dispatch_queue_t queue = dispatch_queue_create("dev.fde2e.engine.engine-output", DISPATCH_QUEUE_SERIAL);
  dispatch_source_t source = dispatch_source_create(DISPATCH_SOURCE_TYPE_READ, (uintptr_t)readFd, 0, queue);
  __block NSMutableString *pending = [NSMutableString string];
  dispatch_source_set_event_handler(source, ^{
    char buf[4096];
    ssize_t n = read(readFd, buf, sizeof(buf));
    if (n <= 0) { dispatch_source_cancel(source); return; }
    NSString *chunk = [[NSString alloc] initWithBytes:buf length:(NSUInteger)n encoding:NSUTF8StringEncoding];
    if (chunk == nil) return;
    logLine(chunk);
    for (NSString *row in [chunk componentsSeparatedByString:@"\n"]) {
      NSString *trimmed = [row stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
      if (trimmed.length > 0) gLastLog = trimmed;
    }
    [pending appendString:chunk];
    NSRange newline = [pending rangeOfString:@"\n"];
    while (newline.location != NSNotFound) {
      NSString *line = [pending substringToIndex:newline.location];
      [pending deleteCharactersInRange:NSMakeRange(0, newline.location + 1)];
      if ([line hasPrefix:@"{"]) {
        NSData *data = [line dataUsingEncoding:NSUTF8StringEncoding];
        id parsed = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
        if ([parsed isKindOfClass:NSDictionary.class] && [parsed[@"ready"] boolValue]) gReady = YES;
      }
      newline = [pending rangeOfString:@"\n"];
    }
  });
  dispatch_source_set_cancel_handler(source, ^{ close(readFd); });
  dispatch_resume(source);
  task.terminationHandler = ^(NSTask *t) {
    if (t == gTask) {
      gReady = NO;
      if (gLastError == nil && !gStopping) {
        gLastError = gLastLog.length > 0
          ? [NSString stringWithFormat:@"engine exited with code %d: %@", t.terminationStatus, gLastLog]
          : [NSString stringWithFormat:@"engine exited with code %d", t.terminationStatus];
        logLine(gLastError);
      }
      gTask = nil;
    }
  };
  @try {
    [task launch];
  } @catch (NSException *exception) {
    gLastError = [NSString stringWithFormat:@"spawn failed: %@", exception.reason ?: @"unknown"];
    logLine(gLastError);
    gTask = nil;
    return NO;
  }
  return YES;
}

static NSDictionary *engineStatus(void) {
  NSMutableDictionary *status = [NSMutableDictionary dictionary];
  status[@"ok"] = @YES;
  status[@"ready"] = @(gReady);
  status[@"pid"] = @(getpid());
  status[@"port"] = @(gPort);
  status[@"bind"] = gBindHost;
  status[@"configured"] = @(gConfigured);
  status[@"running"] = @(gTask != nil);
  status[@"state"] = gReady ? @"ready" : (gTask != nil ? @"starting" : (gLastError != nil ? @"failed" : @"stopped"));
  if (gTask != nil) status[@"enginePid"] = @(gTask.processIdentifier);
  if (gTokenFile.length > 0) status[@"tokenFile"] = gTokenFile;
  if (gEnginePath.length > 0) status[@"engine"] = gEnginePath;
  status[@"engineVersion"] = engineVersionFromPath(gEnginePath);
  if (gViewerDir.length > 0) status[@"viewerDir"] = gViewerDir;
  status[@"codecs"] = gCodecs;
  status[@"fps"] = @(gFps);
  status[@"bundlePath"] = bundlePath();
  if (gLastError.length > 0) status[@"error"] = gLastError;
  status[@"permissions"] = permissionSnapshot();
  return status;
}

static void applyConfig(NSDictionary *cfg) {
  id port = cfg[@"port"];
  if ([port isKindOfClass:NSNumber.class]) gPort = [port intValue];
  id fps = cfg[@"fps"];
  if ([fps isKindOfClass:NSNumber.class] && [fps intValue] > 0) gFps = [fps intValue];
  id bmin = cfg[@"bitrateMin"];
  if ([bmin isKindOfClass:NSNumber.class]) gBitrateMin = [bmin longLongValue];
  id bstart = cfg[@"bitrateStart"];
  if ([bstart isKindOfClass:NSNumber.class]) gBitrateStart = [bstart longLongValue];
  id bmax = cfg[@"bitrateMax"];
  if ([bmax isKindOfClass:NSNumber.class]) gBitrateMax = [bmax longLongValue];
  id codecs = cfg[@"codecs"];
  if ([codecs isKindOfClass:NSArray.class]) {
    gCodecs = [NSMutableArray array];
    for (id item in (NSArray *)codecs) if ([item isKindOfClass:NSString.class]) [gCodecs addObject:item];
  }
  id encoder = cfg[@"encoder"];
  if ([encoder isKindOfClass:NSString.class] && [encoder length] > 0) gEncoder = encoder;
  id audio = cfg[@"audioOutput"];
  if ([audio isKindOfClass:NSString.class] && [audio length] > 0) gAudioOutput = audio;
  id attach = cfg[@"audioAttached"];
  if ([attach isKindOfClass:NSNumber.class]) gAudioAttached = [attach boolValue];
  id token = cfg[@"tokenFile"];
  if ([token isKindOfClass:NSString.class] && [token length] > 0) gTokenFile = token;
  id viewer = cfg[@"viewerDir"];
  if ([viewer isKindOfClass:NSString.class] && [viewer length] > 0) gViewerDir = viewer;
  id bind = cfg[@"bind"];
  if ([bind isKindOfClass:NSString.class] && [bind length] > 0) gBindHost = bind;
  id backend = cfg[@"backend"];
  if ([backend isKindOfClass:NSString.class] && [backend length] > 0) gBackendName = backend;
  if (gPort > 0) gConfigured = YES;
}

static NSString *statusJson(void) {
  NSData *data = [NSJSONSerialization dataWithJSONObject:engineStatus() options:0 error:nil];
  return [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
}

static NSString *handleRequest(NSDictionary *request) {
  NSString *cmd = request[@"cmd"];
  if ([cmd isEqualToString:@"status"]) return statusJson();
  if ([cmd isEqualToString:@"permissions"]) {
    NSData *data = [NSJSONSerialization dataWithJSONObject:permissionSnapshot() options:0 error:nil];
    return [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
  }
  if ([cmd isEqualToString:@"request"]) {
    requestPermission([request[@"permission"] isKindOfClass:NSString.class] ? request[@"permission"] : @"");
    NSData *data = [NSJSONSerialization dataWithJSONObject:permissionSnapshot() options:0 error:nil];
    return [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
  }
  if ([cmd isEqualToString:@"ensure"]) {
    NSDictionary *cfg = [request[@"config"] isKindOfClass:NSDictionary.class] ? request[@"config"] : @{};
    applyConfig(cfg);
    if (!gConfigured) return @"{\"ok\":false,\"error\":\"missing port\"}";
    BOOL wasRunning = (gTask != nil);
    sendStopToEngine();
    BOOL ok = spawnEngine();
    NSMutableDictionary *out = [NSMutableDictionary dictionaryWithDictionary:engineStatus()];
    out[@"spawned"] = @(ok);
    out[@"restarted"] = @(wasRunning);
    NSData *data = [NSJSONSerialization dataWithJSONObject:out options:0 error:nil];
    return [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
  }
  if ([cmd isEqualToString:@"stop-engine"]) {
    sendStopToEngine();
    return @"{\"ok\":true,\"stopped\":true}";
  }
  if ([cmd isEqualToString:@"stop"] || [cmd isEqualToString:@"quit"] || [cmd isEqualToString:@"shutdown"]) {
    gStopping = YES;
    sendStopToEngine();
    unlink(gSocketPath.UTF8String);
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(100 * NSEC_PER_MSEC)), dispatch_get_main_queue(), ^{ exit(0); });
    return @"{\"ok\":true,\"stopped\":true}";
  }
  return @"{\"ok\":false,\"error\":\"unknown command\"}";
}

static BOOL socketHasLiveOwner(NSString *path) {
  int fd = socket(AF_UNIX, SOCK_STREAM, 0);
  if (fd < 0) return NO;
  struct sockaddr_un addr;
  memset(&addr, 0, sizeof(addr));
  addr.sun_family = AF_UNIX;
  strlcpy(addr.sun_path, path.UTF8String, sizeof(addr.sun_path));
  BOOL live = connect(fd, (struct sockaddr *)&addr, sizeof(addr)) == 0;
  close(fd);
  return live;
}

static void handleClient(int fd) {
  char buf[65536];
  ssize_t n = read(fd, buf, sizeof(buf) - 1);
  if (n <= 0) { close(fd); return; }
  buf[n] = 0;
  NSString *text = [[NSString alloc] initWithBytes:buf length:(NSUInteger)n encoding:NSUTF8StringEncoding];
  NSDictionary *request = nil;
  if (text != nil) {
    NSData *data = [text dataUsingEncoding:NSUTF8StringEncoding];
    id parsed = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
    if ([parsed isKindOfClass:NSDictionary.class]) request = parsed;
  }
  NSString *reply = request != nil ? handleRequest(request) : @"{\"ok\":false,\"error\":\"bad json\"}";
  writeRuntimeFiles();
  NSString *line = [reply stringByAppendingString:@"\n"];
  ssize_t ignored = write(fd, line.UTF8String, strlen(line.UTF8String));
  (void)ignored;
  close(fd);
}

static int bindControlSocket(NSString *path) {
  NSString *dir = path.stringByDeletingLastPathComponent;
  [[NSFileManager defaultManager] createDirectoryAtPath:dir withIntermediateDirectories:YES attributes:@{ NSFilePosixPermissions: @(0700) } error:nil];
  if (socketHasLiveOwner(path)) {
    logLine([NSString stringWithFormat:@"control socket already owned: %@", path]);
    return -2;
  }
  unlink(path.UTF8String);
  int fd = socket(AF_UNIX, SOCK_STREAM, 0);
  if (fd < 0) return -1;
  struct sockaddr_un addr;
  memset(&addr, 0, sizeof(addr));
  addr.sun_family = AF_UNIX;
  strlcpy(addr.sun_path, path.UTF8String, sizeof(addr.sun_path));
  if (bind(fd, (struct sockaddr *)&addr, sizeof(addr)) != 0) { close(fd); return -1; }
  chmod(path.UTF8String, 0600);
  if (listen(fd, 16) != 0) { close(fd); return -1; }
  return fd;
}

static void writeProbeFile(NSString *path) {
  NSMutableDictionary *snapshot = [permissionSnapshot() mutableCopy];
  snapshot[@"bundlePath"] = bundlePath();
  snapshot[@"pid"] = @(getpid());
  NSData *data = [NSJSONSerialization dataWithJSONObject:snapshot options:NSJSONWritingPrettyPrinted error:nil];
  [data writeToFile:path atomically:YES];
}

int main(int argc, char **argv) {
  @autoreleasepool {
    signal(SIGPIPE, SIG_IGN);
    gCodecs = [NSMutableArray array];
    NSString *probeFile = nil;
    NSString *requestKind = nil;
    BOOL idle = NO;
    NSMutableArray *args = [NSMutableArray array];
    for (int i = 0; i < argc; i++) [args addObject:[NSString stringWithUTF8String:argv[i]]];
    for (NSUInteger i = 1; i < args.count; i++) {
      NSString *arg = args[i];
      NSString *next = (i + 1 < args.count) ? args[i + 1] : nil;
      if ([arg isEqualToString:@"--socket"] && next) { gSocketPath = next; i++; }
      else if ([arg isEqualToString:@"--engine"] && next) { gEnginePath = next; i++; }
      else if ([arg isEqualToString:@"--viewer-dir"] && next) { gViewerDir = next; i++; }
      else if ([arg isEqualToString:@"--log"] && next) { gLogPath = next; i++; }
      else if ([arg isEqualToString:@"--token-file"] && next) { gTokenFile = next; i++; }
      else if ([arg isEqualToString:@"--bind"] && next) { gBindHost = next; i++; }
      else if ([arg isEqualToString:@"--backend"] && next) { gBackendName = next; i++; }
      else if ([arg isEqualToString:@"--port"] && next) { gPort = next.intValue; gConfigured = YES; i++; }
      else if ([arg isEqualToString:@"--fps"] && next) { gFps = next.intValue; i++; }
      else if ([arg isEqualToString:@"--bitrate-min"] && next) { gBitrateMin = next.longLongValue; i++; }
      else if ([arg isEqualToString:@"--bitrate-start"] && next) { gBitrateStart = next.longLongValue; i++; }
      else if ([arg isEqualToString:@"--bitrate-max"] && next) { gBitrateMax = next.longLongValue; i++; }
      else if ([arg isEqualToString:@"--codec"] && next) { [gCodecs addObject:next]; i++; }
      else if ([arg isEqualToString:@"--encoder"] && next) { gEncoder = next; i++; }
      else if ([arg isEqualToString:@"--audio-output"] && next) { gAudioOutput = next; i++; }
      else if ([arg isEqualToString:@"--audio-attached"]) { gAudioAttached = YES; }
      else if ([arg isEqualToString:@"--probe-file"] && next) { probeFile = next; i++; }
      else if ([arg isEqualToString:@"--request-permission"] && next) { requestKind = next; i++; }
      else if ([arg isEqualToString:@"--idle"]) { idle = YES; }
    }
    if (probeFile != nil && requestKind == nil) { writeProbeFile(probeFile); return 0; }
    if (requestKind != nil) {
      requestPermission(requestKind);
      // 系统提示是异步弹窗，短暂停留让提示注册完成。
      usleep(800 * 1000);
      if (probeFile != nil) writeProbeFile(probeFile);
      return 0;
    }

    NSString *envSocket = NSProcessInfo.processInfo.environment[@"DESK_ENGINE_SOCKET"];
    NSString *stateRoot = envSocket.length > 0 ? envSocket.stringByDeletingLastPathComponent : [NSHomeDirectory() stringByAppendingPathComponent:@".local/state/fde2e-desk"];
    if (gSocketPath.length == 0) gSocketPath = envSocket.length > 0 ? envSocket : [stateRoot stringByAppendingPathComponent:@"desk-engine.sock"];
    if (gLogPath.length == 0) gLogPath = [stateRoot stringByAppendingPathComponent:@"engine.log"];
    if (gEnginePath.length == 0) gEnginePath = findEngineInBundle();
    if (gViewerDir.length == 0) {
      NSString *bundleViewer = [bundlePath() stringByAppendingPathComponent:@"Contents/Resources/viewer"];
      if ([[NSFileManager defaultManager] fileExistsAtPath:bundleViewer]) gViewerDir = bundleViewer;
    }
    if (gBackendName.length == 0 && [NSBundle.mainBundle.bundleIdentifier isEqualToString:@"dev.fde2e.engine"]) gBackendName = @"macos";
    if (idle) { gPort = 0; gConfigured = NO; }
    if (gLogPath.length > 0) {
      NSString *dir = gLogPath.stringByDeletingLastPathComponent;
      [[NSFileManager defaultManager] createDirectoryAtPath:dir withIntermediateDirectories:YES attributes:@{ NSFilePosixPermissions: @(0700) } error:nil];
      gLogFd = open(gLogPath.UTF8String, O_CREAT | O_WRONLY | O_APPEND, 0600);
    }
    [NSApplication sharedApplication];
    [NSApp setActivationPolicy:NSApplicationActivationPolicyProhibited];

    int listenFd = bindControlSocket(gSocketPath);
    if (listenFd == -2) return 0;
    if (listenFd < 0) { logLine([NSString stringWithFormat:@"cannot bind control socket: %@", gSocketPath]); return 1; }
    gListenFd = listenFd;
    dispatch_queue_t queue = dispatch_queue_create("dev.fde2e.engine.control", DISPATCH_QUEUE_SERIAL);
    dispatch_source_t source = dispatch_source_create(DISPATCH_SOURCE_TYPE_READ, (uintptr_t)listenFd, 0, queue);
    dispatch_source_set_event_handler(source, ^{
      int client = accept(listenFd, NULL, NULL);
      if (client >= 0) handleClient(client);
    });
    dispatch_resume(source);
    gStateDir = gSocketPath.stringByDeletingLastPathComponent;
    startHeartbeat();
    writeRuntimeFiles();

    dispatch_queue_t mainQueue = dispatch_get_main_queue();
    for (int sig = 0; sig < 2; sig++) {
      int signo = sig == 0 ? SIGTERM : SIGINT;
      dispatch_source_t sigSource = dispatch_source_create(DISPATCH_SOURCE_TYPE_SIGNAL, (uintptr_t)signo, 0, mainQueue);
      dispatch_source_set_event_handler(sigSource, ^{
        gStopping = YES;
        sendStopToEngine();
        unlink(gSocketPath.UTF8String);
        exit(0);
      });
      dispatch_resume(sigSource);
    }
    dispatch_async(mainQueue, ^{
      if (gConfigured) {
        if (spawnEngine()) logLine([NSString stringWithFormat:@"engine started port=%d cod=%@", gPort, [gCodecs componentsJoinedByString:@","]]);
        else logLine(@"engine spawn failed; control socket stays up for diagnostics");
        writeRuntimeFiles();
      } else {
        logLine(@"idle: waiting for ensure");
      }
    });
    dispatch_main();
  }
  return 0;
}
