package bridge

import "testing"

func ptr(v uint64) *uint64 { return &v }

// laneInUse 决定信号灯亮不亮：判错会让界面要么谎称在工作，要么把正在用的编码说成空闲。
func TestLaneInUse(t *testing.T) {
	cases := []struct {
		name        string
		encoding    bool
		subscribers *uint64
		want        bool
	}{
		// 正在产帧，无论有没有订阅者计数，都算在工作。
		{"frames flowing", true, nil, true},
		{"frames flowing with viewer", true, ptr(1), true},
		// 画面静止但有人连着：编码通道被占用，算在工作——这正是用户要的那条。
		{"static screen with viewer", false, ptr(2), true},
		// 没人连：就是空闲，即使 lane 配好了。
		{"idle lane", false, ptr(0), false},
		// 老引擎不报订阅者数：不猜，不声称在工作。
		{"unknown subscriber count", false, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := laneInUse(c.encoding, c.subscribers); got != c.want {
				t.Fatalf("laneInUse(%v, %v) = %v, want %v", c.encoding, c.subscribers, got, c.want)
			}
		})
	}
}
