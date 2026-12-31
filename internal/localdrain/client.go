package localdrain

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// attempts bounds resending after other launchers took the sequence number.
const attempts = 32

// Client is the launcher's end. Give every workload that can run at the same
// time its own holder name: resuming a name ends it for all who used it.
type Client struct {
	Socket, Host string
	Key          ed25519.PrivateKey // the launcher's own key
	poll         time.Duration      // between receipt checks, one second if zero
}

// Drain closes admission and returns nil only once no CI guest is left on the
// host. Jobs already running finish first, so bound the wait with ctx. After any
// return, an error included, the drain may be in place until Resume.
func (c *Client) Drain(ctx context.Context, holder string) error {
	boot, err := c.send(ctx, holder, false)
	if err != nil {
		return err
	}
	for {
		st, err := c.state(ctx, holder)
		switch {
		case err != nil:
			return err
		case st.Boot == "": // the supervisor restarted and has no sample yet
		case st.Boot != boot:
			return errors.New("localdrain: the host rebooted and dropped the drain")
		case !st.Held:
			return errors.New("localdrain: the drain is no longer held")
		case st.Released:
			return nil
		}
		if err := c.pause(ctx); err != nil {
			return fmt.Errorf("localdrain: not released: %w", err)
		}
	}
}

// Resume gives the host back for this holder. Admission reopens once no holder
// is left.
func (c *Client) Resume(ctx context.Context, holder string) error {
	_, err := c.send(ctx, holder, true)
	return err
}

// send signs one request for the current boot and returns that boot.
func (c *Client) send(ctx context.Context, holder string, resume bool) (string, error) {
	if len(c.Key) != ed25519.PrivateKeySize {
		return "", errors.New("localdrain: launcher key required")
	}
	for sent := 1; ; {
		st, err := c.state(ctx, holder)
		if err != nil {
			return "", err
		}
		if st.Boot == "" {
			if err := c.pause(ctx); err != nil {
				return "", fmt.Errorf("localdrain: the supervisor has no sample yet: %w", err)
			}
			continue
		}
		raw, sig, err := supervisor.SignDrain(c.Key, supervisor.DrainRequest{Host: c.Host, Boot: st.Boot, Holder: holder,
			Seq: st.Seq + 1, Expires: time.Now().Add(supervisor.MaxLease), Resume: resume})
		if err != nil {
			return "", err
		}
		body, err := json.Marshal(message{raw, sig})
		if err != nil {
			return "", err
		}
		if _, err = c.call(ctx, http.MethodPost, "/drain", body); err == nil {
			return st.Boot, nil
		}
		// Only a sequence number that moved on is worth another try.
		if now, stateErr := c.state(ctx, holder); stateErr != nil || now.Seq == st.Seq || sent == attempts {
			return "", err
		}
		sent++
	}
}

func (c *Client) state(ctx context.Context, holder string) (st state, err error) {
	raw, err := c.call(ctx, http.MethodGet, "/state?"+url.Values{"holder": {holder}}.Encode(), nil)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("localdrain: %w", err)
	}
	return st, nil
}

func (c *Client) call(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	if err := private(filepath.Dir(c.Socket)); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localdrain"+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("localdrain: %w", err)
	}
	client := http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", c.Socket)
		}}}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("localdrain: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxMessage))
	if err != nil {
		return nil, fmt.Errorf("localdrain: %w", err)
	}
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("localdrain: refused: %s", strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (c *Client) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(cmp.Or(c.poll, time.Second)):
		return nil
	}
}
