package render

import (
	"io"
	"net/http"

	"github.com/ugorji/go/codec"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/proto"
)

// Protobuf encodes a protobuf message using its generated schema.
type Protobuf struct {
	// Data is the generated protobuf message to encode.
	Data proto.Message
}

// WriteHeaders supplies the protobuf content type.
func (Protobuf) WriteHeaders(h http.Header) { contentType(h, "application/x-protobuf") }

// Render marshals the message before writing it.
func (r Protobuf) Render(w io.Writer) error {
	b, err := proto.Marshal(r.Data)
	return writeEncoded(w, b, err)
}

// MsgPack encodes Data as MessagePack using codec field tags.
type MsgPack struct {
	// Data is the value to encode using codec field tags.
	Data any
}

// WriteHeaders supplies the MessagePack content type.
func (MsgPack) WriteHeaders(h http.Header) { contentType(h, "application/msgpack") }

// Render encodes Data into a temporary buffer before writing it.
func (r MsgPack) Render(w io.Writer) error {
	var b []byte
	var handle codec.MsgpackHandle
	err := codec.NewEncoderBytes(&b, &handle).Encode(r.Data)
	return writeEncoded(w, b, err)
}

// BSON encodes a BSON document using bson field tags.
type BSON struct {
	// Data is the document to encode using bson field tags.
	Data any
}

// WriteHeaders supplies the BSON content type.
func (BSON) WriteHeaders(h http.Header) { contentType(h, "application/bson") }

// Render marshals the document before writing it.
func (r BSON) Render(w io.Writer) error {
	b, err := bson.Marshal(r.Data)
	return writeEncoded(w, b, err)
}
