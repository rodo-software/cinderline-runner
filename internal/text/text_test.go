package text

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
)

// An error's code is its own: one wrapped in more text has none, as the
// text then says more than the code. The text is the carried error's, and
// errors.Is sees through.
func TestOf(t *testing.T) {
	base := errors.New("stopped at the time limit")
	coded := Wrap(fmt.Errorf("%w (1h0m0s)", base), "time_limit", Values{"limit": "1h0m0s"})
	for _, tc := range []struct {
		name string
		err  error
		want Coded
	}{
		{"coded", coded, Coded{"time_limit", Values{"limit": "1h0m0s"}}},
		{"wrapped in more text", fmt.Errorf("check: %w", coded), Coded{}},
		{"plain", base, Coded{}},
		{"nil", nil, Coded{}},
	} {
		if got := Of(tc.err); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Of = %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if coded.Error() != "stopped at the time limit (1h0m0s)" || !errors.Is(coded, base) {
		t.Errorf("Wrap = %q, Is %v; want the text as it was and the error inside", coded, errors.Is(coded, base))
	}
}
