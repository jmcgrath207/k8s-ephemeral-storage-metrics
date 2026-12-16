package pod

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// ClampedInt64 is an int64 that decodes a JSON integer outside the int64 range
// by clamping it to math.MaxInt64 or math.MinInt64.
//
// The kubelet /stats/summary API reports filesystem stats as uint64. An NFS
// mount (for example OCI File Storage) reports capacityBytes = 2^63, one above
// math.MaxInt64. With a plain int64 field, json.Unmarshal fails for the whole
// node summary, and every pod on that node loses its metrics.
type ClampedInt64 int64

// UnmarshalJSON implements json.Unmarshaler.
func (c *ClampedInt64) UnmarshalJSON(b []byte) error {
	// Same as a plain int64: null leaves the value unchanged.
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	v, err := strconv.ParseInt(string(b), 10, 64)
	if err == nil {
		*c = ClampedInt64(v)
		return nil
	}
	if errors.Is(err, strconv.ErrRange) {
		if b[0] == '-' {
			*c = math.MinInt64
		} else {
			*c = math.MaxInt64
		}
		return nil
	}
	return fmt.Errorf("decode %s as an integer: %w", b, err)
}
