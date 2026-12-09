package bridge

import (
	"testing"
)

// lanesWriting 是「信号灯」的唯一判据，判错会让界面撒谎，必须单测。
func TestLanesWritingUsesDeltaNotState(t *testing.T) {
	s := &Server{}

	// 首次采样：没有上一个值，一律不算在编码——没观测到就不能声称在动。
	first := s.lanesWriting(map[videoCodec]uint64{"hevc": 100, "av1": 0})
	if first["hevc"] || first["av1"] {
		t.Fatalf("first sample must not claim activity, got %+v", first)
	}

	// 第二次：hevc 涨了 = 正在编码；av1 没动 = 空闲（即使它能用、已注册）。
	second := s.lanesWriting(map[videoCodec]uint64{"hevc": 160, "av1": 0})
	if !second["hevc"] {
		t.Fatalf("hevc grew 100->160, want encoding=true")
	}
	if second["av1"] {
		t.Fatalf("av1 stayed 0, want encoding=false")
	}

	// 第三次：hevc 停了（观众离开）= 不再编码；计数不归零也不影响判断。
	third := s.lanesWriting(map[videoCodec]uint64{"hevc": 160, "av1": 0})
	if third["hevc"] {
		t.Fatalf("hevc stuck at 160, want encoding=false")
	}

	// 第四次：hevc 重新涨 = 又有人在看。
	fourth := s.lanesWriting(map[videoCodec]uint64{"hevc": 200, "av1": 0})
	if !fourth["hevc"] {
		t.Fatalf("hevc grew again 160->200, want encoding=true")
	}
}

// AV1 在 M1 上注册但从不产帧：它的 state 会说 hardware_active，但 encoded 永远是 0。
// 信号灯必须跟着 encoded 走，不能被 state 带偏。
func TestIdleLaneNotReportedAsEncoding(t *testing.T) {
	s := &Server{}
	s.lanesWriting(map[videoCodec]uint64{"av1": 0})
	got := s.lanesWriting(map[videoCodec]uint64{"av1": 0})
	if got["av1"] {
		t.Fatalf("av1 encoded stayed 0 across samples, want encoding=false")
	}
}

// 引擎重启后计数归零再重新增长，也要能正确识别。
func TestCounterResetTreatedAsNotEncoding(t *testing.T) {
	s := &Server{}
	s.lanesWriting(map[videoCodec]uint64{"h264": 500})
	// 归零：current < previous，不算在编（这是重启，不是工作）。
	got := s.lanesWriting(map[videoCodec]uint64{"h264": 0})
	if got["h264"] {
		t.Fatalf("counter reset 500->0 must not read as encoding")
	}
	// 重新开始产帧。
	got = s.lanesWriting(map[videoCodec]uint64{"h264": 30})
	if !got["h264"] {
		t.Fatalf("counter 0->30 after reset should read as encoding")
	}
}
