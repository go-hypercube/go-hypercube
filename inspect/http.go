package inspect

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/preview"
)

// transport observes outbound calls without issuing duplicate requests or owning connections.
type transport struct {
	// next is the caller-owned transport.
	next http.RoundTripper
	// inspector receives detached metadata.
	inspector *Inspector
}

// Transport decorates an outbound client transport. Nil uses http.DefaultTransport.
func (i *Inspector) Transport(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return &transport{next: next, inspector: i}
}

// RoundTrip preserves the underlying response, error and body ownership.
func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if event.Suppressed(r.Context()) {
		return t.next.RoundTrip(r)
	}
	ctx := event.StartActivity(r.Context())
	a := event.ActivityFrom(ctx)
	started := time.Now()
	destination := r.URL.Scheme + "://" + r.URL.Host + r.URL.EscapedPath()
	o := Observation{ID: a.ID, Category: "http", Title: r.Method + " " + destination, Status: "started", Data: map[string]string{"method": r.Method, "destination": destination}}
	request := r.Clone(ctx)
	var reqBody *preview.Buffer
	if t.inspector.options.Previews.Headers {
		o.Data["request_headers"], o.Truncated = preview.Headers(r.Header)
	}
	if t.inspector.options.Previews.Bodies && request.Body != nil && request.Body != http.NoBody {
		reqBody = &preview.Buffer{}
		request.Body = &preview.Body{ReadCloser: request.Body, Buffer: reqBody}
	}
	t.inspector.Record(ctx, o)
	resp, err := t.next.RoundTrip(request)
	o.Status = "completed"
	if err != nil {
		o.Status = "failed"
		o.Error = errorDescription(err)
	}
	o.Duration = time.Since(started)
	o.Time = time.Now().UTC()
	if resp != nil {
		o.Data["status"] = strconv.Itoa(resp.StatusCode)
		if resp.StatusCode >= 500 {
			o.Status = "failed"
		}
		if t.inspector.options.Previews.Headers {
			v, cut := preview.Headers(resp.Header)
			o.Data["response_headers"] = v
			o.Truncated = o.Truncated || cut
		}
	}
	// Requests may be read concurrently by a transport after RoundTrip returns;
	// Buffer snapshots synchronize with those reads and never retain the request.
	if reqBody != nil {
		v, cut := reqBody.Text(r.Header.Get("Content-Type"))
		o.Data["request_body"] = v
		o.Truncated = o.Truncated || cut
	}
	t.inspector.Record(ctx, o)
	if resp != nil && resp.Body != nil && t.inspector.options.Previews.Bodies {
		contentType := resp.Header.Get("Content-Type")
		buffer := &preview.Buffer{}
		captureCtx := recordContext(ctx)
		resp.Body = &observedBody{Body: preview.Body{ReadCloser: resp.Body, Buffer: buffer}, finish: func() {
			data := make(map[string]string, len(o.Data)+1)
			for k, v := range o.Data {
				data[k] = v
			}
			v, cut := buffer.Text(contentType)
			data["response_body"] = v
			snapshot := o
			snapshot.Data = data
			snapshot.Truncated = snapshot.Truncated || cut
			snapshot.Time = time.Now().UTC()
			t.inspector.Record(captureCtx, snapshot)
		}}
	}
	return resp, err
}

// observedBody snapshots consumed bytes when its caller closes the response stream.
type observedBody struct {
	// Body delegates reads and closure to the original stream.
	preview.Body
	// once prevents duplicate observation after repeated closes.
	once sync.Once
	// finish retains only bounded buffers, scalar metadata and activity context.
	finish func()
}

// Close preserves the exact underlying close result and records one final body snapshot.
func (b *observedBody) Close() error { err := b.ReadCloser.Close(); b.once.Do(b.finish); return err }

// recordContext detaches execution identities without retaining arbitrary request context values.
func recordContext(ctx context.Context) context.Context {
	return event.WithActivity(context.Background(), event.ActivityFrom(ctx))
}
