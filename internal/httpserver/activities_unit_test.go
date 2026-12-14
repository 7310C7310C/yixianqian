package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestActivitySigninCodeValidation(t *testing.T) {
	if !validSigninCode("0123") || validSigninCode("123") || validSigninCode("12a4") {
		t.Fatal("validSigninCode must require four digits and preserve leading zeros")
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"code":"0123"}`))
	req.Header.Set("Content-Type", "application/json")
	if got := decodeSigninCode(req); got != "0123" {
		t.Fatalf("decode string code = %q", got)
	}
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"code":1234}`))
	req.Header.Set("Content-Type", "application/json")
	if got := decodeSigninCode(req); got != "1234" {
		t.Fatalf("decode numeric code = %q", got)
	}
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"code":true}`))
	req.Header.Set("Content-Type", "application/json")
	if got := decodeSigninCode(req); got != "" {
		t.Fatalf("decode bool code = %q", got)
	}
}
