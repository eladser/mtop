package ollama

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

type Client struct {
	base       string
	hc         *http.Client
	shapes     map[string]Shape     // by name@digest
	showFailed map[string]time.Time // when /api/show last failed, by name@digest
	noMetrics  time.Time            // when /metrics last failed
}

func New(base string) *Client {
	return &Client{base: base, hc: &http.Client{Timeout: 3 * time.Second}}
}

// Host is the host:port of the server, for labelling rows when more
// than one ollama is being watched. url.Parse so a userinfo or path in
// the base url doesn't leak into the label.
func (c *Client) Host() string {
	if u, err := url.Parse(c.base); err == nil && u.Host != "" {
		return u.Host
	}
	return c.base
}

type Model struct {
	Name          string    `json:"name"`
	Size          int64     `json:"size"`
	SizeVRAM      int64     `json:"size_vram"`
	ExpiresAt     time.Time `json:"expires_at"`
	Details       Details   `json:"details"`
	ContextLength int       `json:"context_length"` // undocumented, but /api/ps sends it
	Digest        string    `json:"digest"`
	Runner        string    `json:"runner"` // mlx, ggml or llamacpp, 0.40 and later
}

type Details struct {
	ParameterSize     string `json:"parameter_size"`
	QuantizationLevel string `json:"quantization_level"`
}

type listResponse struct {
	Models []Model `json:"models"`
}

// Loaded returns models currently in memory (what `ollama ps` shows).
func (c *Client) Loaded() ([]Model, error) {
	var r listResponse
	if err := c.get("/api/ps", &r); err != nil {
		return nil, err
	}
	return r.Models, nil
}

// CountsDraft reports whether /api/ps gets the size right for a model with
// a separate draft model. Before 0.41 the draft's size replaced the main
// model's, and it always read as all on GPU (ollama#20886).
func (c *Client) CountsDraft() bool {
	var r struct {
		Version string `json:"version"`
	}
	if c.get("/api/version", &r) != nil {
		return false
	}
	var major, minor int
	fmt.Sscanf(r.Version, "%d.%d", &major, &minor)
	return major > 0 || minor >= 41 || minor == 0 // 0.0.0 is a build from source
}

// Metrics returns the /metrics page, new in 0.41. Older servers write a line
// to their log for every 404, so a failure is only retried after a minute.
func (c *Client) Metrics() (string, error) {
	if time.Since(c.noMetrics) < time.Minute {
		return "", errors.New("ollama: no /metrics")
	}
	body, err := c.text("/metrics")
	if err != nil {
		c.noMetrics = time.Now()
	}
	return body, err
}

func (c *Client) text(path string) (string, error) {
	resp, err := c.hc.Get(c.base + path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("ollama: %s", resp.Status)
	}
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// OnDisk returns how many models are pulled locally.
func (c *Client) OnDisk() (int, error) {
	var r listResponse
	if err := c.get("/api/tags", &r); err != nil {
		return 0, err
	}
	return len(r.Models), nil
}

// Unload drops a model from memory now. There's no dedicated endpoint
// for this; a generate call with keep_alive 0 and no prompt is how
// `ollama stop` does it too.
func (c *Client) Unload(model string) error {
	body, err := json.Marshal(struct {
		Model     string `json:"model"`
		KeepAlive int    `json:"keep_alive"`
	}{model, 0})
	if err != nil {
		return err
	}
	resp, err := c.hc.Post(c.base+"/api/generate", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama: %s", resp.Status)
	}
	return nil
}

// Overdue reports a model that should have expired but is still loaded.
// Happens more than it should; this is what the u key is for.
func (m Model) Overdue() bool {
	return !m.ExpiresAt.IsZero() && time.Now().After(m.ExpiresAt)
}

func (c *Client) get(path string, v any) error {
	resp, err := c.hc.Get(c.base + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("ollama: %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (c *Client) post(path string, body, v any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := c.hc.Post(c.base+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("ollama: %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}
