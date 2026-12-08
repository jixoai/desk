package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// WatchGrant is a short-lived spectator credential minted from the owner token.
type WatchGrant struct {
	Token string `json:"token"`
	Scope string `json:"scope"`
}

// MintWatchGrant asks the engine for a single-connection spectator grant.
//
// The owner token dials /stream as a controller, and the engine refuses a second
// controller while another viewer owns input. A watch grant dials as a spectator, which
// the engine admits alongside an existing viewer, so the bridge can carry the picture
// without taking control away from the WebSocket viewer that is still using it.
func MintWatchGrant(ctx context.Context, port int, token string, ttl time.Duration) (WatchGrant, error) {
	seconds := int(ttl / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/grants/watch?ttl=%d&connections=1", port, seconds)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return WatchGrant{}, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return WatchGrant{}, fmt.Errorf("watch grant: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<10))
	if err != nil {
		return WatchGrant{}, fmt.Errorf("watch grant: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return WatchGrant{}, fmt.Errorf("watch grant: HTTP %s", response.Status)
	}
	var grant WatchGrant
	if err := json.Unmarshal(body, &grant); err != nil {
		return WatchGrant{}, fmt.Errorf("watch grant: %w", err)
	}
	if grant.Token == "" {
		return WatchGrant{}, fmt.Errorf("watch grant: empty token")
	}
	return grant, nil
}
