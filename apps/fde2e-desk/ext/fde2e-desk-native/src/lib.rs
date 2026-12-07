//! fde2e desk 的 macOS 系统探针。
//!
//! 只做 TSX 够不到的事：读 TCC（隐私授权）状态、深链到系统设置面板。
//! 派生状态（待重启生效、下一步、完成判定）都在 src/model.ts，保持纯函数。

#![allow(non_snake_case)]

use std::ffi::c_void;

use nsh_core::prelude::*;

#[native_module("fde2e-desk-native")]
fn native(registry: &mut Registry) {
    registry.module::<Permissions>();
}

#[link(name = "CoreGraphics", kind = "framework")]
unsafe extern "C" {
    fn CGPreflightScreenCaptureAccess() -> bool;
    fn CGRequestScreenCaptureAccess() -> bool;
}

#[link(name = "ApplicationServices", kind = "framework")]
unsafe extern "C" {
    fn AXIsProcessTrusted() -> bool;
    /// 带提示的版本：首次调用会弹出系统授权对话框，并把本应用加入「辅助功能」列表。
    fn AXIsProcessTrustedWithOptions(options: *const c_void) -> bool;
    /// 选项字典里「是否弹窗」的键。必须用系统自己导出的这个常量做键：
    /// AXIsProcessTrustedWithOptions 内部就是用同一个对象查表的。
    static kAXTrustedCheckOptionPrompt: *const c_void;
}

#[link(name = "CoreFoundation", kind = "framework")]
unsafe extern "C" {
    fn CFDictionaryCreate(
        allocator: *const c_void,
        keys: *const *const c_void,
        values: *const *const c_void,
        num_values: isize,
        key_callbacks: *const c_void,
        value_callbacks: *const c_void,
    ) -> *const c_void;
    fn CFRelease(cf: *const c_void);
    static kCFBooleanTrue: *const c_void;
    /// 字典的键/值回调：按 CFEqual（内容）比较并 retain，不能用 NULL
    /// 回调（那样按键的指针比较，系统拿自己的常量查表会查不到）。
    static kCFTypeDictionaryKeyCallBacks: u8;
    static kCFTypeDictionaryValueCallBacks: u8;
}

#[link(name = "IOKit", kind = "framework")]
unsafe extern "C" {
    fn IOHIDCheckAccess(request: u32) -> u32;
}

/// 本应用的 bundle id；`tccutil` 用它定位要清理的授权记录。
const APP_ID: &str = "dev.fde2e.desk";

/// 用系统 open 打开一个 URL。
fn open_url(url: &str) -> bool {
    std::process::Command::new("/usr/bin/open")
        .arg(url)
        .status()
        .map(|status| status.success())
        .unwrap_or(false)
}

/// 授权探针与设置深链。
#[module]
pub struct Permissions;

#[module]
impl Permissions {
    /// 屏幕录制是否已授权（预检，不弹系统提示）。
    pub fn screen_recording() -> bool {
        unsafe { CGPreflightScreenCaptureAccess() }
    }

    /// 请求屏幕录制授权：首次调用会弹系统提示，返回当时的判定。
    pub fn request_screen_recording() -> bool {
        unsafe { CGRequestScreenCaptureAccess() }
    }

    /// 辅助功能是否已授权。
    pub fn accessibility() -> bool {
        unsafe { AXIsProcessTrusted() }
    }

    /// 请求辅助功能授权：首次调用弹系统对话框，并把本应用加入列表。
    ///
    /// 只有应用主动请求过，macOS 才会把它列进「隐私与安全性 → 辅助功能」，
    /// 否则用户在那个面板里根本找不到本应用、无从勾选。
    pub fn request_accessibility() -> bool {
        unsafe {
            // 键用系统常量、回调用 kCFType*（内容比较 + retain）。
            // 曾经用 NULL 回调 + 自建同文字符串做键：字典按键的指针比较，
            // 系统拿自己的常量查不到值 → CFGetTypeID(NULL) → 段错误。
            let keys = [kAXTrustedCheckOptionPrompt];
            let values = [kCFBooleanTrue];
            let callbacks_key = &kCFTypeDictionaryKeyCallBacks as *const u8 as *const c_void;
            let callbacks_value = &kCFTypeDictionaryValueCallBacks as *const u8 as *const c_void;
            let options = CFDictionaryCreate(
                std::ptr::null(),
                keys.as_ptr(),
                values.as_ptr(),
                1,
                callbacks_key,
                callbacks_value,
            );
            if options.is_null() {
                return AXIsProcessTrusted();
            }
            let verdict = AXIsProcessTrustedWithOptions(options);
            CFRelease(options);
            verdict
        }
    }

    /// 本应用所在 `.app` 包的绝对路径；不在应用包内（如 `nsh run`）时返回空串。
    ///
    /// 用于「重启生效」：拉起同一个包的新实例，而不是依赖应用名。
    pub fn app_bundle_path() -> String {
        let exe = match std::env::current_exe() {
            Ok(path) => path,
            Err(_) => return String::new(),
        };
        let mut bundle = exe;
        // <App>.app/Contents/MacOS/<exe> -> <App>.app
        for _ in 0..3 {
            if !bundle.pop() {
                return String::new();
            }
        }
        let is_app = bundle
            .extension()
            .map(|extension| extension == "app")
            .unwrap_or(false);
        if is_app {
            bundle.to_string_lossy().into_owned()
        } else {
            String::new()
        }
    }

    /// 输入监控（可选）：0 已授权，1 被拒，2 未决定。
    pub fn input_monitoring() -> u32 {
        unsafe { IOHIDCheckAccess(0) }
    }

    /// 打开对应的系统设置面板；面板名不认识时返回 false。
    ///
    /// macOS 13 起隐私面板的宿主换成了 `PrivacySecurity.extension`，旧式
    /// `com.apple.preference.security` 深链在 macOS 26 上会落到「隐私与安全性」
    /// 根页而不是具体面板（实机复现），所以先走新式，失败再退旧式。
    pub fn open_settings(pane: String) -> bool {
        let anchor = match pane.as_str() {
            "accessibility" => "Privacy_Accessibility",
            "screen_recording" => "Privacy_ScreenCapture",
            "input_monitoring" => "Privacy_ListenEvent",
            _ => return false,
        };
        let modern = format!(
            "x-apple.systempreferences:com.apple.settings.PrivacySecurity.extension?{anchor}"
        );
        if open_url(&modern) {
            return true;
        }
        let legacy =
            format!("x-apple.systempreferences:com.apple.preference.security?{anchor}");
        open_url(&legacy)
    }

    /// 清掉本应用在 TCC 里的授权记录。
    ///
    /// 用于「授权记录与新版本对不上」的修复：换签名身份（ad-hoc → Developer ID）
    /// 后，旧记录会占着应用名却匹配不上新代码要求，表现为面板里开关已勾、
    /// 探针却一直 false。重置后重新走一次授权即可。
    pub fn reset_permissions() -> bool {
        let mut all_ok = true;
        for service in ["Accessibility", "ScreenCapture", "ListenEvent"] {
            let ok = std::process::Command::new("/usr/bin/tccutil")
                .args(["reset", service, APP_ID])
                .status()
                .map(|status| status.success())
                .unwrap_or(false);
            if !ok {
                all_ok = false;
            }
        }
        all_ok
    }
}
