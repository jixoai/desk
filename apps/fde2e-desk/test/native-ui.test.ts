// Native (headless) test: runs under `nsh test` on macOS/Linux/Windows.
// It covers the pure routing/tone logic without opening a window or touching TCC.
import { expect, test } from "nsh/test";
import { DEFAULT_POLICY, laneStates } from "../src/codec-policy";
import { initialPage, routeFor } from "../src/ui-routing";
import { lanePresentation, stepPresentation } from "../src/ui-state";

test("routing: all granted goes to service, reset returns to permissions", () => {
  expect(initialPage(false)).toBe("permissions");
  expect(initialPage(true)).toBe("service");
  expect(routeFor("permissions", true, false)).toBe("service");
  expect(routeFor("service", false, true)).toBe("permissions");
});

test("step tones: granted/submitted/pending map to success/warning/secondary", () => {
  expect(stepPresentation("granted").badgeTone).toBe("success");
  expect(stepPresentation("submitted").badgeTone).toBe("warning");
  expect(stepPresentation("pending").badgeTone).toBe("secondary");
});

test("lane tones: software is warning, idle is muted", () => {
  const software = laneStates({ ...DEFAULT_POLICY, hevc: "always" }, [
    { codec: "hevc", hardware: false, encoding: true, subscribers: 1 },
  ], true).hevc;
  expect(lanePresentation(software).badgeTone).toBe("warning");
  expect(lanePresentation(software).text).toContain("软编");

  const idle = laneStates(DEFAULT_POLICY, [
    { codec: "hevc", hardware: true, encoding: false, subscribers: 0 },
  ], true).hevc;
  expect(lanePresentation(idle).badgeTone).toBe("secondary");
  expect(lanePresentation(idle).dot).toBe("muted");
});
