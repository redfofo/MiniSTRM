package auth

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ministrm/internal/database"
)

func TestHashVerifyAndSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(db)
	bootstrapPW, err := mgr.Initialize(ctx)
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if len(bootstrapPW) < 10 {
		t.Fatalf("expected bootstrap password >= 10 chars, got %q", bootstrapPW)
	}

	if _, _, err := mgr.Login(ctx, AdminUsername, "wrong-password", "10.0.0.1"); err != ErrInvalidCredentials {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}

	tok, st, err := mgr.Login(ctx, AdminUsername, bootstrapPW, "10.0.0.1")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if !st.Authenticated || !st.MustChange {
		t.Fatalf("unexpected login status: %+v", st)
	}
	if !mgr.Authenticate(ctx, tok) {
		t.Fatal("expected valid session token")
	}

	if err := mgr.ChangePassword(ctx, bootstrapPW, "new-strong-password-123"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	// Existing sessions must be invalidated on password change.
	if mgr.Authenticate(ctx, tok) {
		t.Fatal("expected old session invalidated after password change")
	}
	tok2, st2, err := mgr.Login(ctx, AdminUsername, "new-strong-password-123", "10.0.0.1")
	if err != nil {
		t.Fatalf("re-login: %v", err)
	}
	if st2.MustChange {
		t.Fatal("expected MustChange=false after password change")
	}
	if err := mgr.Logout(ctx, tok2); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if mgr.Authenticate(ctx, tok2) {
		t.Fatal("expected session invalid after logout")
	}
}

func TestRateLimiting(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(db)
	if _, err := mgr.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	for range MaxLoginFailures {
		_, _, err := mgr.Login(ctx, AdminUsername, "bad-pass", "192.0.2.5")
		if err != ErrInvalidCredentials {
			t.Fatalf("expected ErrInvalidCredentials, got %v", err)
		}
	}
	if _, _, err := mgr.Login(ctx, AdminUsername, "bad-pass", "192.0.2.5"); err != ErrRateLimited {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}
}

func TestVerifyPythonPBKDF2HashCompatibility(t *testing.T) {
	// Generated directly by Python hashlib.pbkdf2_hmac('sha256', b'MiniSTRMCompat!2026', b'0123456789abcdef', 310000).
	const pyHash = "pbkdf2_sha256$310000$MDEyMzQ1Njc4OWFiY2RlZg==$nkUrGgtbyT8vkJzQ4q4Xh5nb29P9IOMhLyreoNgecGg="
	if !VerifyPassword("MiniSTRMCompat!2026", pyHash) {
		t.Fatal("failed to verify Python-generated PBKDF2 hash")
	}
	if VerifyPassword("WrongPassword", pyHash) {
		t.Fatal("wrong password should not verify")
	}
}

func TestPersistentSessionAndConcurrentLogout(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(db)
	pw, err := mgr.Initialize(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := mgr.Login(ctx, AdminUsername, pw, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	var expiresAt float64
	if err := db.QueryRow(ctx, `SELECT expires_at FROM auth_sessions WHERE token_hash=?`, sessionTokenHash(tok)).Scan(&expiresAt); err != nil {
		t.Fatal(err)
	}
	if expiresAt < float64(time.Now().Add(365*24*time.Hour).Unix()) {
		t.Fatalf("expected persistent session expiry far in future, got %f", expiresAt)
	}

	// Concurrent Authenticate during Logout must never resurrect the deleted session.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = mgr.Authenticate(ctx, tok)
				}
			}
		}()
	}
	if err := mgr.Logout(ctx, tok); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()
	if mgr.Authenticate(ctx, tok) {
		t.Fatal("expected logged-out session to stay invalid after concurrent Authenticate calls")
	}
}

