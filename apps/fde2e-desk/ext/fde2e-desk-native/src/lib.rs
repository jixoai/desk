//! fde2e desk 的 macOS 系统探针。
//!
//! 只做 TSX 够不到的事：读 TCC（隐私授权）状态、深链到系统设置面板。
//! 派生状态（待重启生效、下一步、完成判定）都在 src/model.ts，保持纯函数。

#![allow(non_snake_case)]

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
}

#[link(name = "IOKit", kind = "framework")]
unsafe extern "C" {
    fn IOHIDCheckAccess(request: u32) -> u32;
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

    /// 输入监控（可选）：0 已授权，1 被拒，2 未决定。
    pub fn input_monitoring() -> u32 {
        unsafe { IOHIDCheckAccess(0) }
    }

    /// 打开对应的系统设置面板；面板名不认识时返回 false。
    pub fn open_settings(pane: String) -> bool {
        let anchor = match pane.as_str() {
            "accessibility" => {
                "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"
            }
            "screen_recording" => {
                "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"
            }
            "input_monitoring" => {
                "x-apple.systempreferences:com.apple.preference.security?Privacy_ListenEvent"
            }
            _ => return false,
        };
        std::process::Command::new("/usr/bin/open")
            .arg(anchor)
            .status()
            .map(|status| status.success())
            .unwrap_or(false)
    }
}
