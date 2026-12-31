package payload

import "github.com/go-hypercube/go-hypercube/appkey"

// FromKeys constructs protection from application-derived purpose keys.
func FromKeys(keys appkey.Set, requireAll bool) (*Protector, error) {
	if !keys.Valid() {
		return nil, ErrInvalidOptions
	}
	o := Options{ActiveKeyID: keys.ActiveID(), Keys: map[string][]byte{}, RequireAll: requireAll}
	for _, id := range keys.IDs() {
		o.Keys[id], _ = keys.Key(id)
	}
	return New(o)
}

// ActiveKeyID identifies the key used for new ciphertext.
func (p *Protector) ActiveKeyID() string {
	if p == nil {
		return ""
	}
	return p.options.ActiveKeyID
}

// EnvelopeKeyID validates the framing prefix and returns the retained key identifier.
func EnvelopeKeyID(b []byte) (string, error) {
	if len(b) < 7 || string(b[:4]) != "HCJP" || b[4] != 1 || b[5] != 1 {
		return "", ErrInvalidEnvelope
	}
	n := int(b[6])
	if n < 1 || n > 64 || len(b) < 7+n+29 || !keyIDPattern.Match(b[7:7+n]) {
		return "", ErrInvalidEnvelope
	}
	return string(b[7 : 7+n]), nil
}
