package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"testing"

	"github.com/7310C7310C/yixianqian/internal/pii"
)

func sealWithLegacyKey(t *testing.T, secret, plain string) []byte {
	t.Helper()
	block, err := aes.NewCipher(pii.LegacyKey(secret))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	return gcm.Seal(nonce, nonce, []byte(plain), nil)
}

func TestBuildRotationPlanSkipsAlreadyRotatedRows(t *testing.T) {
	const oldSecret = "old-session-secret-0123456789abcdef"
	const newSecret = "new-pii-secret-0123456789abcdef"
	const plain = "11010519491231002X"

	current, err := pii.Seal(newSecret, plain)
	if err != nil {
		t.Fatal(err)
	}
	legacy := sealWithLegacyKey(t, oldSecret, plain)
	oldDomain, err := pii.Seal(oldSecret, plain)
	if err != nil {
		t.Fatal(err)
	}

	plan, err := buildRotationPlan([]rotationRow{
		{id: 1, cipher: current},
		{id: 2, cipher: legacy},
		{id: 3, cipher: oldDomain},
	}, oldSecret, newSecret)
	if err != nil {
		t.Fatalf("buildRotationPlan: %v", err)
	}
	if plan.already != 1 {
		t.Fatalf("already = %d, want 1", plan.already)
	}
	if len(plan.rows) != 2 {
		t.Fatalf("rotate rows = %d, want 2", len(plan.rows))
	}
	for _, row := range plan.rows {
		if row.id == 1 {
			t.Fatal("row already using the current key must not be rewritten")
		}
		if bytes.Equal(row.sealed, current) {
			t.Fatalf("row %d kept old ciphertext", row.id)
		}
		got, usedLegacy, err := pii.Open(newSecret, row.sealed)
		if err != nil || usedLegacy || got != plain {
			t.Fatalf("row %d reopened: plain=%q legacy=%v err=%v", row.id, got, usedLegacy, err)
		}
		if row.hash != pii.Hash(newSecret, plain) {
			t.Fatalf("row %d hash mismatch", row.id)
		}
	}

	// 全部已轮换时应返回 rotate=0 的空计划；autodeploy 据此跳过一次轮换分支。
	plan, err = buildRotationPlan([]rotationRow{{id: 1, cipher: current}}, oldSecret, newSecret)
	if err != nil {
		t.Fatal(err)
	}
	if plan.already != 1 || len(plan.rows) != 0 {
		t.Fatalf("all-rotated plan = already:%d rows:%d, want 1/0", plan.already, len(plan.rows))
	}
}
