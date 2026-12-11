// Package storage defines portable object storage, signed transfers, and multipart
// uploads. Drivers own their resources; applications own authorization and deadlines.
// Invalid inputs return ErrInvalidKey, ErrInvalidOptions, or ErrInvalidPart;
// callers inspect these sentinels with errors.Is. Backend and cancellation causes
// remain available through wrapping. ErrNotFound refers to committed objects,
// while ErrUploadNotFound refers to absent or ended multipart sessions.
package storage

import (
	"context"
	"io"
	"net/http"
	"time"
)

// Store combines the capabilities implemented by the first-party storage drivers.
// Implementations are safe for concurrent use. Operations honor ctx; arbitrary
// supplied readers must themselves unblock on cancellation. Transport failures
// may leave a write's committed outcome unknown. Do not blindly replay a reader.
type Store interface {
	ObjectStore
	URLSigner
	MultipartStore
}

// ObjectStore manages portable keys. Successful writes publish complete objects;
// failed local writes preserve the previous object. Readers may finish older versions.
// Mutation results are observations after publication. On unversioned backends,
// concurrent writes can replace the object before its attributes are observed.
// A conflicting observation of known attributes can return ErrObjectChanged.
// A mutable null version in a versioning-suspended bucket has the same limitation.
type ObjectStore interface {
	// Put consumes body without closing it; unknown lengths are supported.
	Put(ctx context.Context, key string, body io.Reader, options PutOptions) (ObjectInfo, error)
	// Open returns a caller-owned reader or ErrNotFound. Keep ctx alive until it is closed.
	Open(ctx context.Context, key string) (Reader, error)
	// Stat returns detached attributes or ErrNotFound.
	Stat(ctx context.Context, key string) (ObjectInfo, error)
	// Delete succeeds when key does not exist.
	Delete(ctx context.Context, key string) error
	// List returns key-ascending summaries matching a literal prefix. Pages are
	// not snapshots across concurrent mutations. Tokens belong to this store/prefix.
	// Malformed or mismatched tokens return ErrInvalidOptions.
	List(ctx context.Context, options ListOptions) (ObjectPage, error)
	// Copy overwrites destination within this store, preserving content metadata.
	// Copying a key onto itself is equivalent to Stat. An absent source returns ErrNotFound.
	Copy(ctx context.Context, source, destination string) (ObjectInfo, error)
}

// Reader streams one object version and must be closed by its caller.
type Reader interface {
	io.ReadCloser
	// Info returns detached attributes for the opened version.
	Info() ObjectInfo
}

// PutOptions describes caller-supplied object attributes.
type PutOptions struct {
	// ContentType defaults to application/octet-stream. It must be a valid MIME
	// value without HTTP-forbidden controls or surrounding whitespace.
	ContentType string
	// Metadata uses case-insensitive ASCII token keys and printable ASCII values
	// without leading/trailing spaces, which HTTP transports would otherwise trim.
	// Normalization lowercases keys, rejects collisions, and caps total bytes at 2 KiB.
	Metadata map[string]string
}

// ObjectInfo describes a committed object snapshot. A mutation result may observe
// a concurrent later writer on an unversioned backend. Reader.Info always describes
// the same response as its bytes. ETag does not attest metadata or publication identity.
type ObjectInfo struct {
	// Key identifies the object within its store.
	Key string
	// Size is the full content length in bytes.
	Size int64
	// ContentType is the stored MIME content type.
	ContentType string
	// Metadata contains detached, lowercase user attributes.
	Metadata map[string]string
	// LastModified is the last successful publication time.
	LastModified time.Time
	// ETag is an opaque provider validator, including any provider quoting.
	ETag string
}

// ObjectSummary contains the attributes available without a separate Stat call.
type ObjectSummary struct {
	// Key identifies the object.
	Key string
	// Size is its content length.
	Size int64
	// LastModified is its publication time.
	LastModified time.Time
	// ETag is its opaque validator.
	ETag string
}

// ListOptions selects one flat prefix-listing page.
type ListOptions struct {
	// Prefix is a literal key prefix; empty selects all keys.
	Prefix string
	// Token is an opaque continuation from the same store and prefix.
	Token string
	// Limit defaults to 100 and cannot exceed 1000.
	Limit int
}

// ObjectPage contains a bounded listing result.
type ObjectPage struct {
	// Objects are ordered by key, ascending.
	Objects []ObjectSummary
	// NextToken is empty at the end of the listing.
	NextToken string
}

// URLSigner issues reusable bearer grants, bound to method, key, and required
// headers. Expiry is checked at request start; credentials may expire sooner.
// Signing does not authorize callers or guarantee a particular uploaded size.
// Unconfigured signing returns ErrSigningUnavailable.
// Header comparison follows backend canonicalization; native SigV4 may accept
// spacing-equivalent values. Clients must send the returned headers as issued.
type URLSigner interface {
	// SignGet grants a download, including native HTTP range requests.
	SignGet(ctx context.Context, key string, options GetSignOptions) (SignedRequest, error)
	// SignPut grants a single-request upload with selected content metadata,
	// bound using the backend's header canonicalization rules.
	SignPut(ctx context.Context, key string, options PutSignOptions) (SignedRequest, error)
}

// GetSignOptions configures a signed download.
type GetSignOptions struct {
	// Expiry is an explicit positive whole-second lifetime, at most seven days.
	Expiry time.Duration
}

// PutSignOptions configures a signed single-request upload.
type PutSignOptions struct {
	// Expiry is an explicit positive whole-second lifetime, at most seven days.
	Expiry time.Duration
	// PutOptions selects the signed content type and user metadata under the
	// backend's header canonicalization rules, rather than byte-exact whitespace.
	PutOptions
}

// SignedRequest describes the HTTP request a client must make without alteration.
type SignedRequest struct {
	// URL is the bearer credential; do not log it.
	URL string
	// Method is the required HTTP method.
	Method string
	// Headers must be sent alongside the URL.
	Headers http.Header
	// ExpiresAt is the signature's deadline; provider credentials can expire earlier.
	ExpiresAt time.Time
}

// MultipartStore manages resumable uploads. Applications persist and authorize
// ownership of Upload references. Parts remain invisible until completion.
// Absent or ended uploads return ErrUploadNotFound, except idempotent abort.
// Invalid part ordering, sizes, or ETags return ErrInvalidPart.
type MultipartStore interface {
	// BeginMultipart creates a persistent upload with immutable content attributes.
	BeginMultipart(ctx context.Context, key string, options PutOptions) (Upload, error)
	// SignPart permits uploading or replacing one numbered part.
	SignPart(ctx context.Context, upload Upload, number int, options PartSignOptions) (SignedRequest, error)
	// ListParts returns accepted parts so a client can resume an upload.
	// Invalid tokens return ErrInvalidOptions; ended uploads return ErrUploadNotFound.
	ListParts(ctx context.Context, upload Upload, options PartListOptions) (PartPage, error)
	// CompleteMultipart requires contiguous ascending parts beginning at one and
	// exact ETags. A successful completion replaces the destination atomically.
	// Completion of an ended upload returns ErrUploadNotFound.
	CompleteMultipart(ctx context.Context, upload Upload, parts []CompletedPart) (ObjectInfo, error)
	// AbortMultipart discards incomplete work. Missing or ended uploads succeed,
	// including an empty ID with a valid key. Invalid keys still return ErrInvalidKey.
	AbortMultipart(ctx context.Context, upload Upload) error
}

// Upload identifies an unfinished upload within the selected store.
type Upload struct {
	// ID is opaque and is not an authorization credential.
	ID string
	// Key is the eventual destination key.
	Key string
}

// PartSignOptions configures a signed part upload.
type PartSignOptions struct {
	// Expiry is a positive whole-second lifetime, at most seven days.
	Expiry time.Duration
}

// CompletedPart selects an accepted part for completion.
type CompletedPart struct {
	// Number is in [1, 10000].
	Number int
	// ETag must match the accepted part exactly, including provider quoting.
	ETag string
}

// PartInfo describes an accepted multipart part.
type PartInfo struct {
	// Number identifies the part in the upload.
	Number int
	// ETag is the opaque validator used at completion.
	ETag string
	// Size is the part's length in bytes.
	Size int64
}

// PartListOptions selects a page of accepted parts.
type PartListOptions struct {
	// Token is an opaque continuation for this upload/store.
	Token string
	// Limit defaults to 100 and cannot exceed 1000.
	Limit int
}

// PartPage contains accepted parts in ascending number order.
type PartPage struct {
	// Parts contains at most the requested limit.
	Parts []PartInfo
	// NextToken is empty after the last part.
	NextToken string
}
