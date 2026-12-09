// Package feed downloads GTFS Realtime feeds and tells new snapshots from repeats.
package feed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bozsikarmand/gtfsrt-delays/internal/gtfsrt"
)

// Outcome of a fetch.
const (
	New       = "NEW"
	Duplicate = "DUPLICATE"
	Error     = "ERROR"
)

// MaxBody caps a feed download.
const MaxBody = 64 << 20

// KeyPlaceholder in a feed URL is replaced by the API key.
const KeyPlaceholder = "{key}"

// Result is one download. Err never contains the URL or the key.
type Result struct {
	Feed     string
	Status   int
	FeedTS   uint64
	Bytes    int
	Body     []byte
	Outcome  string
	Err      error
	Duration time.Duration
}

// Fetcher downloads feeds. It remembers the last header timestamp per feed.
type Fetcher struct {
	Client  *http.Client
	Key     string
	Retries int
	Backoff time.Duration

	mu   sync.Mutex
	last map[string]uint64
}

// NewFetcher returns a fetcher with a 20 second timeout and one retry.
func NewFetcher(key string) *Fetcher {
	return &Fetcher{Client: &http.Client{Timeout: 20 * time.Second}, Key: key, Retries: 1, Backoff: 2 * time.Second}
}

// Fetch downloads one feed. A feed whose header timestamp is not newer than the
// last one is a duplicate; a feed without a timestamp is always new.
func (f *Fetcher) Fetch(ctx context.Context, name, rawURL string) Result {
	start := time.Now()
	res := f.fetch(ctx, name, rawURL)
	for i := 0; i < f.Retries && res.Err != nil && retryable(res.Status) && ctx.Err() == nil; i++ {
		select {
		case <-ctx.Done():
		case <-time.After(f.Backoff):
			res = f.fetch(ctx, name, rawURL)
		}
	}
	res.Duration = time.Since(start)
	if res.Err != nil {
		res.Outcome = Error
		return res
	}
	ts, ok := gtfsrt.HeaderTimestamp(res.Body)
	res.FeedTS = ts
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last == nil {
		f.last = map[string]uint64{}
	}
	if ok && ts <= f.last[name] {
		res.Outcome = Duplicate
		return res
	}
	if ok {
		f.last[name] = ts
	}
	res.Outcome = New
	return res
}

func retryable(status int) bool { return status == 0 || status == 429 || status >= 500 }

func (f *Fetcher) fetch(ctx context.Context, name, rawURL string) Result {
	res := Result{Feed: name}
	u := strings.ReplaceAll(rawURL, KeyPlaceholder, url.QueryEscape(f.Key))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		res.Err = errors.New("invalid feed URL")
		return res
	}
	req.Header.Set("Accept", "application/x-protobuf, application/octet-stream")
	resp, err := f.Client.Do(req)
	if err != nil {
		res.Err = f.clean(err)
		return res
	}
	defer resp.Body.Close()
	res.Status = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		res.Err = fmt.Errorf("HTTP %d", resp.StatusCode)
		return res
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		res.Err = f.clean(err)
		return res
	}
	if len(body) > MaxBody {
		res.Err = fmt.Errorf("feed larger than %d bytes", MaxBody)
		return res
	}
	res.Body, res.Bytes = body, len(body)
	return res
}

// clean drops the URL from transport errors and removes the key from any text.
func (f *Fetcher) clean(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	msg := err.Error()
	if f.Key != "" {
		msg = strings.ReplaceAll(msg, f.Key, "[key]")
		msg = strings.ReplaceAll(msg, url.QueryEscape(f.Key), "[key]")
	}
	return errors.New(msg)
}
