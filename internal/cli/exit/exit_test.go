package exit

import (
	"errors"
	"fmt"
	"testing"

	"github.com/spf13/cobra"
)

func TestCodes(t *testing.T) {
	if OK != 0 || Failure != 1 || Usage != 2 {
		t.Errorf("exit codes %d %d %d, want 0 1 2", OK, Failure, Usage)
	}
}

func TestCode(t *testing.T) {
	for _, tc := range []struct {
		code     int
		wantNil  bool
		wantText string
	}{
		{OK, true, ""},
		{Failure, false, "exit status 1"},
		{Usage, false, "exit status 2"},
		{7, false, "exit status 7"},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			err := Code(tc.code)
			if tc.wantNil {
				if err != nil {
					t.Fatalf("Code(%d) = %v, want nil", tc.code, err)
				}
				return
			}
			var ee *Error
			if !errors.As(err, &ee) || ee.Code != tc.code {
				t.Fatalf("Code(%d) = %v, want an *Error with that code", tc.code, err)
			}
			if err.Error() != tc.wantText {
				t.Errorf("text %q, want %q", err.Error(), tc.wantText)
			}
			// It is still found when wrapped.
			if !errors.As(fmt.Errorf("wrapped: %w", err), &ee) {
				t.Error("not found through a wrap")
			}
		})
	}
}

func TestUsagef(t *testing.T) {
	err := Usagef("give %s (%d)", "--layer", 4)
	var ue *UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("%T is not a *UsageError", err)
	}
	if ue.Msg != "give --layer (4)" || err.Error() != "give --layer (4)" {
		t.Errorf("message %q, text %q", ue.Msg, err.Error())
	}
	var ee *Error
	if errors.As(err, &ee) {
		t.Error("a usage error is also an exit code error")
	}
}

func TestNoArgs(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	for _, tc := range []struct {
		name    string
		args    []string
		wantMsg string
	}{
		{"none", nil, ""},
		{"empty", []string{}, ""},
		{"one", []string{"extra"}, `unexpected argument "extra"`},
		{"several: the first is named", []string{"a", "b"}, `unexpected argument "a"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := NoArgs(cmd, tc.args)
			if tc.wantMsg == "" {
				if err != nil {
					t.Fatalf("err %v, want nil", err)
				}
				return
			}
			var ue *UsageError
			if !errors.As(err, &ue) || ue.Msg != tc.wantMsg {
				t.Errorf("err %v, want the usage error %q", err, tc.wantMsg)
			}
		})
	}
}
