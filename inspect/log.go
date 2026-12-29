package inspect

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

// logHandler forwards records and captures explicitly structured scalar attributes.
type logHandler struct {
	// next is the caller-owned underlying handler.
	next slog.Handler
	// inspector receives detached records.
	inspector *Inspector
	// attrs holds detached attributes from WithAttrs.
	attrs map[string]string
	// truncated marks attributes omitted by bounded capture.
	truncated bool
	// groups identifies the current nested attribute prefix.
	groups []string
}

// Handler decorates an slog.Handler. Underlying enabling and handling remain authoritative.
func (i *Inspector) Handler(next slog.Handler) slog.Handler {
	return &logHandler{next: next, inspector: i, attrs: make(map[string]string)}
}

// Enabled preserves the underlying level policy.
func (h *logHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

// Handle preserves the original record and error, recording only detached values.
func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	data := make(map[string]string, min(len(h.attrs)+r.NumAttrs()+1, 128))
	for k, v := range h.attrs {
		data[k] = v
	}
	data["level"] = r.Level.String()
	truncated := h.truncated
	r.Attrs(func(a slog.Attr) bool { logAttr(data, h.groups, a, &truncated); return len(data) < 128 })
	truncated = truncated || r.NumAttrs() > 128
	o := Observation{Category: "logs", Instant: true, Truncated: truncated, Title: r.Message, Time: r.Time, Status: "completed", Data: data}
	if r.Level >= slog.LevelError {
		o.Status = "failed"
	}
	h.inspector.Record(ctx, o)
	return h.next.Handle(ctx, r)
}

// logAttr includes scalar values only, avoiding Stringer, LogValuer and arbitrary objects.
func logAttr(data map[string]string, groups []string, a slog.Attr, truncated *bool) {
	if len(groups) >= 16 || len(data) >= 128 {
		*truncated = true
		return
	}
	key := strings.Join(append(append([]string(nil), groups...), a.Key), ".")
	if secret(key) || len(data) >= 128 {
		return
	}
	switch a.Value.Kind() {
	case slog.KindGroup:
		nested := groups
		if a.Key != "" {
			nested = append(append([]string(nil), groups...), a.Key)
		}
		for _, child := range a.Value.Group() {
			logAttr(data, nested, child, truncated)
			if len(data) >= 128 {
				*truncated = true
				break
			}
		}
	case slog.KindString:
		data[key] = a.Value.String()
	case slog.KindBool:
		data[key] = strconv.FormatBool(a.Value.Bool())
	case slog.KindInt64:
		data[key] = strconv.FormatInt(a.Value.Int64(), 10)
	case slog.KindUint64:
		data[key] = strconv.FormatUint(a.Value.Uint64(), 10)
	case slog.KindFloat64:
		data[key] = strconv.FormatFloat(a.Value.Float64(), 'g', -1, 64)
	case slog.KindDuration:
		data[key] = a.Value.Duration().String()
	case slog.KindTime:
		data[key] = a.Value.Time().String()
	default:
		data[key] = fmt.Sprintf("<%s omitted>", a.Value.Kind())
	}
}

// WithAttrs captures scalar attributes while delegating the unchanged originals.
func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := *h
	out.next = h.next.WithAttrs(attrs)
	out.attrs = make(map[string]string, min(len(h.attrs)+len(attrs), 128))
	for k, v := range h.attrs {
		out.attrs[k] = v
	}
	out.truncated = out.truncated || len(attrs) > 128
	for _, a := range attrs[:min(len(attrs), 128)] {
		logAttr(out.attrs, h.groups, a, &out.truncated)
	}
	return &out
}

// WithGroup preserves both output and captured attribute grouping.
func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	out := *h
	out.next = h.next.WithGroup(name)
	if len(h.groups) >= 16 {
		out.truncated = true
	} else {
		out.groups = append(append([]string(nil), h.groups...), name)
	}
	return &out
}
