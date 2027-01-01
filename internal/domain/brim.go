package domain

import (
	"fmt"
	"strings"
)

// BrimType is a value of the brim_type setting (s_keys_map_BrimType in
// PrintConfig.cpp).
type BrimType string

const (
	BrimNone          BrimType = "no_brim"
	BrimAuto          BrimType = "auto_brim" // the slicer's built-in default
	BrimEars          BrimType = "brim_ears"
	BrimPainted       BrimType = "painted"
	BrimOuterOnly     BrimType = "outer_only"
	BrimInnerOnly     BrimType = "inner_only"
	BrimOuterAndInner BrimType = "outer_and_inner"
)

// BrimTypes lists the brim_type values in the order the GUI offers them.
func BrimTypes() []BrimType {
	return []BrimType{BrimAuto, BrimEars, BrimPainted, BrimOuterOnly, BrimInnerOnly, BrimOuterAndInner, BrimNone}
}

// ParseBrimType accepts a brim_type value, case-insensitively.
func ParseBrimType(s string) (BrimType, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	for _, b := range BrimTypes() {
		if t == string(b) {
			return b, nil
		}
	}
	return "", fmt.Errorf("unknown brim type %q (want one of %q)", s, BrimTypes())
}
