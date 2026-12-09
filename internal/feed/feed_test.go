package feed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

const secret = "s3cr3t-key"

func feedBody(ts uint64) []byte {
	h := protowire.AppendTag(nil, 3, protowire.VarintType)
	h = protowire.AppendVarint(h, ts)
	b := protowire.AppendTag(nil, 1, protowire.BytesType)
	return protowire.AppendBytes(b, h)
}

func TestNewAndDuplicate(t *testing.T) {
	var ts atomic.Uint64
	ts.Store(100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(feedBody(ts.Load()))
	}))
	defer srv.Close()

	f := NewFetcher(secret)
	u := srv.URL + "/tu.pb?key=" + KeyPlaceholder
	for i, c := range []struct {
		ts   uint64
		want string
	}{{100, New}, {100, Duplicate}, {99, Duplicate}, {101, New}} {
		ts.Store(c.ts)
		r := f.Fetch(context.Background(), "tu", u)
		if r.Outcome != c.want || r.Err != nil {
			t.Errorf("fetch %d: %s %v, want %s", i, r.Outcome, r.Err, c.want)
		}
		if r.FeedTS != c.ts || r.Status != 200 || r.Bytes == 0 {
			t.Errorf("fetch %d: %+v", i, r)
		}
	}
}

func TestErrorsDoNotLeakKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Close() // connection refused
	f := NewFetcher(secret)
	f.Backoff = time.Millisecond
	r := f.Fetch(context.Background(), "tu", srv.URL+"/x?key="+KeyPlaceholder)
	if r.Outcome != Error || r.Err == nil {
		t.Fatalf("got %+v", r)
	}
	if msg := r.Err.Error(); strings.Contains(msg, secret) || strings.Contains(msg, "key=") || strings.Contains(msg, srv.URL) {
		t.Errorf("error leaks the URL or key: %q", msg)
	}
}

func TestRetryOn5xxNotOn4xx(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		switch {
		case r.URL.Path == "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		case n == 1:
			w.WriteHeader(http.StatusBadGateway)
		default:
			_, _ = w.Write(feedBody(5))
		}
	}))
	defer srv.Close()
	f := NewFetcher("")
	f.Backoff = time.Millisecond
	if r := f.Fetch(context.Background(), "a", srv.URL+"/ok"); r.Outcome != New || calls.Load() != 2 {
		t.Errorf("5xx: %+v after %d calls", r, calls.Load())
	}
	calls.Store(10)
	if r := f.Fetch(context.Background(), "b", srv.URL+"/forbidden"); r.Outcome != Error || r.Status != 403 || calls.Load() != 11 {
		t.Errorf("4xx: %+v after %d calls", r, calls.Load()-10)
	}
}

func TestNoTimestampIsAlwaysNew(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	f := NewFetcher("")
	for range 2 {
		if r := f.Fetch(context.Background(), "x", srv.URL); r.Outcome != New {
			t.Errorf("got %s", r.Outcome)
		}
	}
}
