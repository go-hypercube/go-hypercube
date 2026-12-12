package sqltime

import (
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/stretchr/testify/require"
)

// TestTimestampRoundTrip checks native driver values, SQLite ordering, and precision.
func TestTimestampRoundTrip(t *testing.T) {
	input := time.Date(2030, 1, 2, 3, 4, 5, 123456789, time.FixedZone("offset", 3*60*60))
	want := time.Date(2030, 1, 2, 0, 4, 5, 123456000, time.UTC)
	for _, d := range []database.Dialect{database.Postgres, database.MySQL, database.SQLite} {
		t.Run(string(d), func(t *testing.T) {
			value := Value(d, input)
			var got time.Time
			require.NoError(t, Scan(&got).Scan(value))
			require.Equal(t, want, got)
			if d == database.SQLite {
				require.Equal(t, "2030-01-02T00:04:05.123456Z", value)
				whole := Value(d, want.Truncate(time.Second)).(string)
				require.Less(t, whole, value.(string))
				require.Less(t, value.(string), Value(d, want.Add(time.Second)).(string))
			} else {
				require.IsType(t, time.Time{}, value)
			}
			var optional *time.Time
			require.NoError(t, ScanOptional(&optional).Scan(value))
			require.Equal(t, &want, optional)
			require.NoError(t, ScanOptional(&optional).Scan(nil))
			require.Nil(t, optional)
			require.Nil(t, OptionalValue(d, nil))
			require.Equal(t, value, OptionalValue(d, &input))
		})
	}
	var bytesTime time.Time
	require.NoError(t, Scan(&bytesTime).Scan([]byte("2030-01-02T00:04:05.123456Z")))
	require.Equal(t, want, bytesTime)
	copy := Pointer(input)
	*copy = copy.Add(time.Hour)
	require.Equal(t, want, Normalize(input))
}

// TestInvalidTimestamp verifies that corrupt dates and unexpected NULLs fail scans.
func TestInvalidTimestamp(t *testing.T) {
	for _, input := range []any{nil, "not-a-date", []byte("2030-02-30T00:00:00.000000Z"), int64(1234)} {
		var required time.Time
		require.Error(t, Scan(&required).Scan(input))
		if input != nil {
			var optional *time.Time
			require.Error(t, ScanOptional(&optional).Scan(input))
		}
	}
}
