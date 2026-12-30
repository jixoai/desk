package bridge

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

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

// A missing pin asks the bridge to intersect browser and host capabilities.
func TestVideoCodecFromQuery(t *testing.T) {
	cases := map[string]videoCodec{
		"hevc":    codecH265,
		"HEVC":    codecH265,
		"h265":    codecH265,
		" h265 ":  codecH265,
		"h264":    codecH264,
		"":        codecAuto,
		"auto":    codecAuto,
		"unknown": codecAuto,
		"av1":     codecAV1,
		"AV1":     codecAV1,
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
		{"automatic prefers AV1 when both sides support it", codecAuto, av1AndH26xOffer, codecAV1, true},
		{"automatic chooses HEVC when AV1 is not offered", codecAuto, hevcOffer, codecH265, true},
		{"automatic respects a H.264-only browser", codecAuto, h264Offer, codecH264, true},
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
		{"auto picks AV1 when advertised and offered", codecAuto, av1AndH26xOffer, all, codecAV1, true},
		{"auto picks HEVC when AV1 is absent", codecAuto, av1AndH26xOffer, hardwareOnly, codecH265, true},
		{"auto picks H.264 for a legacy viewer", codecAuto, h264Offer, all, codecH264, true},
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

func TestStrictCodecDoesNotFallBackToAnotherLane(t *testing.T) {
	server := New(Options{Log: slog.Default()})
	defer server.Close()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/offer?codec=hevc&strictCodec=1", strings.NewReader(h264Offer))
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusUnsupportedMediaType || response.Header().Get("X-Desk-RTC-Reason") != "codec_unsupported" {
		t.Fatalf("strict offer = %d, %q; want unsupported codec", response.Code, response.Body.String())
	}
}

// strictCodec without an explicit codec (auto) must not pin a codec mismatch:
// auto selects a compatible host lane instead of returning 415 forever.
func TestStrictCodecWithoutExplicitCodecUsesAuto(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"lanes":[{"codec":"h264","hardware":true}]}`)
	}))
	defer upstream.Close()
	server := New(Options{EnginePort: upstream.Listener.Addr().(*net.TCPAddr).Port, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	defer server.Close()
	viewer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(viewer)
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-time.After(10 * time.Second):
		t.Fatal("viewer ICE gathering did not finish")
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/offer?strictCodec=1", strings.NewReader(viewer.LocalDescription().SDP))
	server.Handler().ServeHTTP(response, request)
	if response.Code == http.StatusUnsupportedMediaType {
		t.Fatalf("strictCodec without codec must not 415: %s", response.Body.String())
	}
	if response.Code != http.StatusCreated || response.Header().Get("X-Desk-RTC-Codec") != "h264" {
		t.Fatalf("strictCodec auto offer = %d codec=%q body=%s", response.Code, response.Header().Get("X-Desk-RTC-Codec"), response.Body.String())
	}
}

// A host with no H.264 lane rejects an explicit H.264 fallback with 415, the
// signal the viewer uses to clear its sticky fallback flag.
func TestStrictCodec415WhenHostHasNoH264Lane(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"lanes":[{"codec":"hevc","hardware":true}]}`)
	}))
	defer upstream.Close()
	server := New(Options{EnginePort: upstream.Listener.Addr().(*net.TCPAddr).Port, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	defer server.Close()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/offer?codec=h264&strictCodec=1", strings.NewReader(hevcOffer))
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusUnsupportedMediaType || response.Header().Get("X-Desk-RTC-Reason") != "codec_unsupported" {
		t.Fatalf("host without h264 should 415: %d %s", response.Code, response.Body.String())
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

func TestAV1CodecRegistersAndUsesAV1Packetizer(t *testing.T) {
	if _, ok := codecAV1.payloader().(*codecs.AV1Payloader); !ok {
		t.Fatalf("AV1 payloader = %T, want *codecs.AV1Payloader", codecAV1.payloader())
	}

	viewer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	if !offerSupportsCodec([]byte(offer.SDP), codecAV1) {
		t.Fatal("test viewer offer does not include AV1")
	}

	server := New(Options{EnginePort: 1})
	peer, err := server.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	track, err := webrtc.NewTrackLocalStaticRTP(codecAV1.capability(), "video", "desk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peer.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	if err := peer.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	answer, err := peer.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answer.SDP, "AV1/90000") {
		t.Fatal("AV1-capable bridge answer omitted AV1")
	}
}

func TestLegacyEngineFallbackAdvertisesOnlyH264(t *testing.T) {
	for _, test := range []struct {
		name    string
		status  int
		payload string
	}{
		{name: "missing capabilities endpoint", status: http.StatusNotFound},
		{name: "empty modern capability list", status: http.StatusOK, payload: `{"lanes":[]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.payload)
			}))
			defer upstream.Close()

			u, err := url.Parse(upstream.URL)
			if err != nil {
				t.Fatal(err)
			}
			_, portText, err := net.SplitHostPort(u.Host)
			if err != nil {
				t.Fatal(err)
			}
			var port int
			if _, err := fmt.Sscan(portText, &port); err != nil {
				t.Fatal(err)
			}

			server := New(Options{EnginePort: port, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
			got := server.advertisedCodecs()
			if len(got) != 1 || got[0] != codecH264 {
				t.Fatalf("advertisedCodecs() = %v, want only h264", got)
			}
		})
	}
}

func TestStreamCodecCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, response, offer, query string
		want                         videoCodec
		ok                           bool
	}{
		{"legacy host modern viewer", "{}", av1AndH26xOffer, "", codecH264, true},
		{"single HEVC engine", `{"encoder":"hevc_videotoolbox","hardware_encoder":true,"encoder_state":"hardware_active"}`, hevcOffer, "", codecH265, true},
		{"single AV1 engine", `{"encoder":"av1_nvenc","hardware_encoder":true,"encoder_state":"hardware_active"}`, av1Offer, "", codecAV1, true},
		{"single software AV1 requires opt-in", `{"encoder":"libsvtav1","hardware_encoder":false,"encoder_state":"software_active"}`, av1Offer, "", codecAV1, false},
		{"modern host legacy viewer", "{\"lanes\":[{\"codec\":\"h264\",\"hardware\":true},{\"codec\":\"hevc\",\"hardware\":true}]}", h264Offer, "h264", codecH264, true},
		{"software AV1 is excluded", "{\"lanes\":[{\"codec\":\"av1\",\"hardware\":false},{\"codec\":\"hevc\",\"hardware\":true}]}", av1AndH26xOffer, "hevc", codecH265, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, tc.response) }))
			defer upstream.Close()
			port := upstream.Listener.Addr().(*net.TCPAddr).Port
			server := New(Options{EnginePort: port, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
			got, ok := bestCodec(codecAV1, []byte(tc.offer), server.advertisedCodecs())
			if ok != tc.ok || got != tc.want || (ok && server.streamCodec(got) != tc.query) {
				t.Fatalf("codec=%q ok=%t query=%q", got, ok, server.streamCodec(got))
			}
		})
	}
}

func TestSingleSoftwareCodecCanBeForced(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"codec":"av1","encoder":"libsvtav1","hardware_encoder":false,"encoder_state":"software_active"}`)
	}))
	defer upstream.Close()

	server := New(Options{
		EnginePort:   upstream.Listener.Addr().(*net.TCPAddr).Port,
		ForcedCodecs: []string{"av1"},
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	got := server.advertisedCodecs()
	if len(got) != 1 || got[0] != codecAV1 {
		t.Fatalf("advertisedCodecs() = %v, want [av1]", got)
	}
	if query := server.streamCodec(codecAV1); query != "" {
		t.Fatalf("single-codec stream query = %q, want empty", query)
	}
}

func TestAdvertisedLanesReportsActualAcceleration(t *testing.T) {
	for _, tc := range []struct {
		name, response, codec, encoder, state string
		forced, hardware                      bool
	}{
		{"upstream hardware", `{"encoder":"videotoolbox","hardware_encoder":true,"encoder_state":"hardware_active"}`, "h264", "videotoolbox", "hardware_active", false, true},
		{"upstream software fallback", `{"encoder":"x264","hardware_encoder":false,"encoder_state":"software_active"}`, "h264", "x264", "software_active", false, false},
		{"single software lane with stale upstream state", `{"codec":"av1","encoder":"libsvtav1","hardware_encoder":false,"encoder_state":"hardware_active"}`, "av1", "libsvtav1", "software_active", false, false},
		{"multi-lane software with stale upstream state", `{"lanes":[{"codec":"av1","encoder":"libsvtav1","hardware":false,"state":"hardware_active"}]}`, "av1", "libsvtav1", "software_active", false, false},
		{"forced software is not hardware", `{"lanes":[{"codec":"av1","encoder":"libsvtav1","hardware":false,"state":"software_active"}]}`, "av1", "libsvtav1", "software_active", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.response)
			}))
			defer upstream.Close()
			opts := Options{EnginePort: upstream.Listener.Addr().(*net.TCPAddr).Port, AllowSoftwareCodecs: true}
			if tc.forced {
				opts.ForcedCodecs = []string{tc.codec}
			}
			server := New(opts)
			lanes := server.advertisedLanes()
			if len(lanes) != 1 {
				t.Fatalf("lanes = %+v", lanes)
			}
			lane := lanes[0]
			if lane.Name != tc.codec || lane.Hardware != tc.hardware || lane.Forced != tc.forced || lane.Encoder != tc.encoder || lane.State != tc.state {
				t.Fatalf("lane = %+v", lane)
			}
		})
	}
}
