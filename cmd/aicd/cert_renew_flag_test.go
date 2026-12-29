package main

import (
	"strings"
	"testing"
	"time"
)

func TestFR20RenewBeforeRequired(t *testing.T) {
	err := validateCertRenewBefore(false, time.Hour, 24*time.Hour)
	if err == nil || !strings.Contains(err.Error(), "sidecar-cert-renew-before") {
		t.Fatalf("missing flag: %v", err)
	}
}

func TestFR20RenewBeforeMustBePositive(t *testing.T) {
	err := validateCertRenewBefore(true, 0, 24*time.Hour)
	if err == nil || !strings.Contains(err.Error(), "sidecar-cert-renew-before") {
		t.Fatalf("zero duration: %v", err)
	}
}

func TestFR20RenewBeforeShorterThanLifetime(t *testing.T) {
	if err := validateCertRenewBefore(true, 24*time.Hour, 24*time.Hour); err == nil {
		t.Fatal("renew-before equal to the lifetime was accepted")
	}
	if err := validateCertRenewBefore(true, 25*time.Hour, 24*time.Hour); err == nil {
		t.Fatal("renew-before longer than the lifetime was accepted")
	}
	if err := validateCertRenewBefore(true, time.Hour, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
}
