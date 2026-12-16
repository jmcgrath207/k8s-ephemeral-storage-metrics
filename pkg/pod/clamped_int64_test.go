package pod

import (
	"encoding/json"
	"math"
	"testing"
)

func TestClampedInt64UnmarshalJSON(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want ClampedInt64
	}{
		{"zero", `0`, 0},
		{"plain", `123456`, 123456},
		{"negative", `-5`, -5},
		{"max int64", `9223372036854775807`, math.MaxInt64},
		// NFS mounts (for example OCI File Storage) report 2^63 bytes of capacity.
		{"max int64 + 1", `9223372036854775808`, math.MaxInt64},
		{"max uint64", `18446744073709551615`, math.MaxInt64},
		{"above uint64", `99999999999999999999999`, math.MaxInt64},
		{"below min int64", `-9223372036854775809`, math.MinInt64},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got ClampedInt64
			if err := json.Unmarshal([]byte(tt.in), &got); err != nil {
				t.Fatalf("unmarshal %s: %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("unmarshal %s = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestClampedInt64UnmarshalJSONNullKeepsValue(t *testing.T) {
	got := ClampedInt64(42)
	if err := json.Unmarshal([]byte(`null`), &got); err != nil {
		t.Fatalf("unmarshal null: %v", err)
	}
	if got != 42 {
		t.Errorf("unmarshal null = %d, want 42 (unchanged, like int64)", got)
	}
}

func TestClampedInt64UnmarshalJSONRejectsNonIntegers(t *testing.T) {
	for _, in := range []string{`"12"`, `1.5`, `true`, `{}`} {
		var got ClampedInt64
		if err := json.Unmarshal([]byte(in), &got); err == nil {
			t.Errorf("unmarshal %s: expected error, got %d", in, got)
		}
	}
}

func TestVolumeUnmarshalClampsOverflow(t *testing.T) {
	const in = `{"name":"nas","availableBytes":9223371872686571520,"capacityBytes":9223372036854775808,"usedBytes":164168204288}`
	var v Volume
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		t.Fatalf("unmarshal volume: %v", err)
	}
	if v.CapacityBytes != math.MaxInt64 {
		t.Errorf("capacity = %d, want %d", v.CapacityBytes, int64(math.MaxInt64))
	}
	if v.AvailableBytes != 9223371872686571520 {
		t.Errorf("available = %d, want 9223371872686571520", v.AvailableBytes)
	}
	if v.UsedBytes != 164168204288 {
		t.Errorf("used = %d, want 164168204288", v.UsedBytes)
	}
}
