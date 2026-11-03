package main

import "testing"

func TestValidPIN(t *testing.T) {
	cases := map[string]bool{
		"123456":  true,
		"000000":  true,
		"999999":  true,
		"12345":   false,
		"1234567": false,
		"12345a":  false,
		"abcdef":  false,
		"":        false,
		"12 456":  false,
	}
	for pin, want := range cases {
		if got := validPIN(pin); got != want {
			t.Errorf("validPIN(%q) = %v, want %v", pin, got, want)
		}
	}
}
