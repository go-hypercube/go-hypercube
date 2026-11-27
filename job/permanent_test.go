package job_test

import (
	"fmt"
	"io/fs"
	"testing"

	"github.com/go-hypercube/go-hypercube/job"
	"github.com/stretchr/testify/require"
)

func TestPermanent(t *testing.T) {
	cause := &fs.PathError{Op: "read", Path: "payload.json", Err: fs.ErrInvalid}
	err := job.Permanent(cause)
	require.EqualError(t, err, cause.Error())
	require.True(t, job.IsPermanent(err))
	require.ErrorIs(t, err, fs.ErrInvalid)
	var pathErr *fs.PathError
	require.ErrorAs(t, err, &pathErr)
	require.Same(t, cause, pathErr)

	require.True(t, job.IsPermanent(fmt.Errorf("decode: %w", err)))
	require.False(t, job.IsPermanent(cause))
	require.False(t, job.IsPermanent(nil))
	require.NoError(t, job.Permanent(nil))
}
