package storage

import "errors"

var (
	// ErrInvalidKey identifies an empty, unsafe, or nonportable object key.
	ErrInvalidKey = errors.New("storage: invalid key")
	// ErrInvalidOptions identifies invalid configuration, metadata, or page/sign options.
	ErrInvalidOptions = errors.New("storage: invalid options")
	// ErrNotFound identifies an absent committed object.
	ErrNotFound = errors.New("storage: object not found")
	// ErrDiskNotFound identifies an unregistered typed disk key.
	ErrDiskNotFound = errors.New("storage: disk not found")
	// ErrSigningUnavailable identifies a driver without signing configuration.
	ErrSigningUnavailable = errors.New("storage: signing unavailable")
	// ErrUploadNotFound identifies an absent or ended multipart upload.
	ErrUploadNotFound = errors.New("storage: multipart upload not found")
	// ErrInvalidPart identifies invalid part numbers, ordering, size, or validators.
	ErrInvalidPart = errors.New("storage: invalid multipart part")
	// ErrClosed identifies an operation on a closed driver.
	ErrClosed = errors.New("storage: closed")
	// ErrObjectChanged means a post-write observation conflicts with the known
	// publication attributes. The write may have committed; reconcile before retrying.
	ErrObjectChanged = errors.New("storage: object changed while confirming write")
)
