// Command fake-engine is a test fixture, not a product binary.
//
// It speaks the engine's NSL1 /stream WebSocket and replays an Annex B H.264
// file at a fixed frame rate, so the bridge can be verified without macOS
// screen-capture permissions. It ACKs nothing, but it does consume client ACKs
// and prints input records.
package main

import (
	"context"
	"encoding/binary"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/coder/websocket"

	"github.com/jixoai/desk/go/internal/nsli"
)

// accessUnit is one H.264 frame: optional parameter sets plus exactly one VCL NAL.
type accessUnit struct {
	data      []byte
	keyframe  bool
	width     uint16
	height    uint16
}

func main() {
	listen := flag.String("listen", "127.0.0.1:18081", "listen address")
	file := flag.String("file", "", "Annex B H.264 file")
	fps := flag.Int("fps", 30, "replay frame rate")
	flag.Parse()

	if *file == "" {
		log.Fatal("fake-engine: --file is required")
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		log.Fatalf("fake-engine: read %s: %v", *file, err)
	}
	units := splitAccessUnits(raw)
	if len(units) == 0 {
		log.Fatal("fake-engine: no access units found")
	}
	// The test asset is 1280x720; the bridge does not otherwise depend on this.
	for i := range units {
		units[i].width, units[i].height = 1280, 720
	}
	log.Printf("fake-engine: %d access units, %d keyframes", len(units), countKeyframes(units))

	httpServer := &http.Server{Addr: *listen, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" {
			http.NotFound(w, r)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			Subprotocols:   []string{"nsl1"},
			OriginPatterns: []string{"*"},
		})
		if err != nil {
			log.Printf("fake-engine: accept: %v", err)
			return
		}
		conn.SetReadLimit(nsli.HeaderSize + 64*1024)
		log.Printf("fake-engine: viewer connected, query=%s proto=%s", r.URL.RawQuery, conn.Subprotocol())
		serve(context.Background(), conn, units, *fps)
	})}

	log.Printf("fake-engine: listening on %s", *listen)
	if err := httpServer.ListenAndServe(); err != nil {
		log.Fatalf("fake-engine: %v", err)
	}
}

func serve(ctx context.Context, conn *websocket.Conn, units []accessUnit, fps int) {
	defer conn.Close(websocket.StatusNormalClosure, "replay done")

	// Drain client messages (ACKs and input) on a separate goroutine.
	go func() {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			message, err := nsli.Parse(data)
			if err != nil {
				continue
			}
			if message.Type == nsli.TypeInput && len(message.Payload) == nsli.InputRecordSize {
				log.Printf("fake-engine: input type=%d code=%d", message.Payload[0],
					binary.BigEndian.Uint16(message.Payload[2:4]))
			}
		}
	}()

	interval := time.Second / time.Duration(fps)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var sequence uint32
	for _, unit := range units {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		payload := make([]byte, 12, 12+len(unit.data))
		binary.BigEndian.PutUint16(payload[0:2], unit.width)
		binary.BigEndian.PutUint16(payload[2:4], unit.height)
		binary.BigEndian.PutUint64(payload[4:12], uint64(time.Now().UnixMicro()))
		payload = append(payload, unit.data...)

		sequence++
		flags := uint16(0)
		if unit.keyframe {
			flags = nsli.FlagKeyframe
		}
		if err := conn.Write(ctx, websocket.MessageBinary, nsli.New(nsli.TypeVideo, flags, 1, sequence, payload)); err != nil {
			return
		}
	}
	// Hold the connection open so the viewer keeps its last frame.
	<-ctx.Done()
}

func countKeyframes(units []accessUnit) int {
	count := 0
	for _, unit := range units {
		if unit.keyframe {
			count++
		}
	}
	return count
}

// splitAccessUnits splits Annex B into frames. The replay asset is encoded with
// one slice per frame, so each VCL NAL closes an access unit.
func splitAccessUnits(raw []byte) []accessUnit {
	nals := splitAnnexB(raw)
	var units []accessUnit
	var current []byte
	var currentKeyframe bool
	hasVCL := false
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		nalType := nal[0] & 0x1f
		current = append(current, []byte{0, 0, 0, 1}...)
		current = append(current, nal...)
		switch {
		case nalType == 5:
			currentKeyframe = true
			hasVCL = true
		case nalType == 1:
			hasVCL = true
		}
		if hasVCL && (nalType == 1 || nalType == 5) {
			units = append(units, accessUnit{data: current, keyframe: currentKeyframe})
			current = nil
			currentKeyframe = false
			hasVCL = false
		}
	}
	return units
}

// splitAnnexB returns NAL units without start codes.
func splitAnnexB(raw []byte) [][]byte {
	var nals [][]byte
	start := -1
	pos := 0
	for pos+3 <= len(raw) {
		if raw[pos] == 0 && raw[pos+1] == 0 && (raw[pos+2] == 1 || (raw[pos+2] == 0 && pos+3 < len(raw) && raw[pos+3] == 1)) {
			if start >= 0 {
				nals = append(nals, raw[start:pos])
			}
			if raw[pos+2] == 1 {
				pos += 3
			} else {
				pos += 4
			}
			start = pos
			continue
		}
		pos++
	}
	if start >= 0 && start < len(raw) {
		nals = append(nals, raw[start:])
	}
	return nals
}
