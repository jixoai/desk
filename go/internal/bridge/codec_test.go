package bridge

import "testing"

const hevcOffer = "v=0\r\n" +
	"m=video 9 UDP/TLS/RTP/SAVPF 96\r\n" +
	"a=rtpmap:96 H265/90000\r\n" +
	"a=fmtp:96 profile-id=1\r\n"

const h264Offer = "v=0\r\n" +
	"m=video 9 UDP/TLS/RTP/SAVPF 102\r\n" +
	"a=rtpmap:102 H264/90000\r\n"

func TestOfferSupportsCodec(t *testing.T) {
	cases := []struct {
		name  string
		offer string
		codec videoCodec
		want  bool
	}{
		{"hevc offer, hevc lane", hevcOffer, codecH265, true},
		{"hevc offer, h264 lane", hevcOffer, codecH264, false},
		{"h264 offer, h264 lane", h264Offer, codecH264, true},
		{"h264 offer, hevc lane", h264Offer, codecH265, false},
		{"empty offer", "", codecH265, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := offerSupportsCodec([]byte(test.offer), test.codec); got != test.want {
				t.Errorf("offerSupportsCodec(%q, %s) = %v, want %v", test.name, test.codec, got, test.want)
			}
		})
	}
}

// The viewer names the codec it wants; the bridge must not silently offer another one,
// because the engine lane decides the payload it packetizes.
func TestVideoCodecFromQuery(t *testing.T) {
	cases := map[string]videoCodec{
		"hevc":  codecH265,
		"HEVC":  codecH265,
		"h265":  codecH265,
		" h265 ": codecH265,
		"h264":  codecH264,
		"":      codecH264,
		"av1":   codecAV1,
		"AV1":   codecAV1,
	}
	for raw, want := range cases {
		if got := videoCodecFromQuery(raw); got != want {
			t.Errorf("videoCodecFromQuery(%q) = %s, want %s", raw, got, want)
		}
	}
}
// The engine runs one lane per codec, so the bridge must pick a lane the browser can
// actually decode instead of relabelling a payload it cannot use.
func TestChooseSessionCodec(t *testing.T) {
	cases := []struct {
		name      string
		requested videoCodec
		offer     string
		want      videoCodec
		ok        bool
	}{
		{"h265 offered, hevc requested", codecH265, hevcOffer, codecH265, true},
		{"h264-only browser, hevc requested", codecH265, h264Offer, codecH264, true},
		{"h264-only browser, h264 requested", codecH264, h264Offer, codecH264, true},
		{"hevc-only browser, h264 requested", codecH264, hevcOffer, codecH265, true},
		{"no video codec at all", codecH265, "v=0\r\n", codecH265, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			codec, ok := chooseSessionCodec(test.requested, []byte(test.offer))
			if codec != test.want || ok != test.ok {
				t.Errorf("chooseSessionCodec(%s) = (%s, %v), want (%s, %v)", test.name, codec, ok, test.want, test.ok)
			}
		})
	}
}
const av1Offer = "v=0\r\n" +
	"m=video 9 UDP/TLS/RTP/SAVPF 45\r\n" +
	"a=rtpmap:45 AV1/90000\r\n"

// A modern Chromium offers every codec it can decode; that is what a host with only
// H.26x hardware lanes has to answer to.
const av1AndH26xOffer = "v=0\r\n" +
	"m=video 9 UDP/TLS/RTP/SAVPF 45 96 102\r\n" +
	"a=rtpmap:45 AV1/90000\r\n" +
	"a=rtpmap:96 H265/90000\r\n" +
	"a=rtpmap:102 H264/90000\r\n"

// A host only advertises lanes it hardware accelerates, so the chooser works against that
// advertised set rather than every codec the engine can be told to build.
func TestBestCodecUsesAdvertisedLanes(t *testing.T) {
	all := []videoCodec{codecH264, codecH265, codecAV1}
	hardwareOnly := []videoCodec{codecH264, codecH265}
	cases := []struct {
		name      string
		requested videoCodec
		offer     string
		available []videoCodec
		want      videoCodec
		ok        bool
	}{
		{"av1 advertised and offered", codecAV1, av1Offer, all, codecAV1, true},
		{"av1 host, modern browser asking av1 on H.26x-only host", codecAV1, av1AndH26xOffer, hardwareOnly, codecH265, true},
		{"av1 host, H.264-only browser", codecAV1, h264Offer, all, codecH264, true},
		{"hevc host, av1-preferring browser", codecH265, av1Offer, all, codecAV1, true},
		{"nothing usable", codecAV1, "v=0\r\n", hardwareOnly, codecAV1, false},
		{"requested not advertised, offers match fallback", codecAV1, hevcOffer, hardwareOnly, codecH265, true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			codec, ok := bestCodec(test.requested, []byte(test.offer), test.available)
			if codec != test.want || ok != test.ok {
				t.Errorf("bestCodec(%s) = (%s, %v), want (%s, %v)", test.name, codec, ok, test.want, test.ok)
			}
		})
	}
}

func TestAV1RtpMapAndCapability(t *testing.T) {
	if !offerSupportsCodec([]byte(av1Offer), codecAV1) {
		t.Error("AV1 offer should be recognised")
	}
	if offerSupportsCodec([]byte(h264Offer), codecAV1) {
		t.Error("an H.264-only offer must not satisfy AV1")
	}
	capability := codecAV1.capability()
	if capability.MimeType != "video/AV1" {
		t.Errorf("AV1 capability mime = %q", capability.MimeType)
	}
}
