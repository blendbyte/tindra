package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/blendbyte/tindra/internal/storage"
)

func (ro *router) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" || req.Password == "" {
		http.Error(w, "email and password are required", http.StatusBadRequest)
		return
	}

	// Per-(IP, account) limit: keying by IP+email prevents a distributed attacker
	// from locking out a target account while still rate-limiting brute-force
	// attempts against any one account from a single IP.
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !ro.loginEmailRL.allow(ip + ":" + strings.ToLower(req.Email)) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}

	if ro.ssoRequired() {
		http.Error(w, "password login disabled", http.StatusForbidden)
		return
	}

	user, err := storage.AuthenticateUser(r.Context(), ro.pool, req.Email, req.Password)
	if err != nil {
		slog.Error("authenticate user", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if user == nil {
		storage.WriteAuditLog(ro.pool, storage.AuditEntry{
			EventType: "auth.login.fail",
			IP:        r.RemoteAddr,
			Details:   map[string]any{"email": req.Email},
		})
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	// MFA step: issue a short-lived challenge token instead of a full session.
	if user.MFAEnabled {
		mfaToken, err := storage.CreateAuthenticatedMFAChallenge(r.Context(), ro.pool, user)
		if err != nil {
			if errors.Is(err, storage.ErrAuthenticationChanged) {
				http.Error(w, "authentication changed; please sign in again", http.StatusUnauthorized)
				return
			}
			slog.Error("create mfa challenge", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{
			"mfa_required": true,
			"mfa_token":    mfaToken,
		})
		return
	}

	session, err := storage.CreateAuthenticatedSession(r.Context(), ro.pool, user)
	if err != nil {
		if errors.Is(err, storage.ErrAuthenticationChanged) {
			http.Error(w, "authentication changed; please sign in again", http.StatusUnauthorized)
			return
		}
		slog.Error("create session", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	storage.WriteAuditLog(ro.pool, storage.AuditEntry{
		EventType: "auth.login.success",
		ActorID:   &user.ID,
		IP:        r.RemoteAddr,
	})

	http.SetCookie(w, &http.Cookie{
		Name:     "tindra_session",
		Value:    session.Token,
		HttpOnly: true,
		Secure:   ro.cookieSecure,
		SameSite: http.SameSiteStrictMode,
		Path:     "/",
		Expires:  session.ExpiresAt,
	})
	w.WriteHeader(http.StatusOK)
}

func (ro *router) handleLogout(w http.ResponseWriter, r *http.Request) {
	clearMFAChallengeCookie(w, ro.cookieSecure)
	// The app names this browser's push endpoint, so signing out also stops
	// its alerts, even if the browser never gets to unsubscribe.
	var body struct {
		PushEndpoint string `json:"push_endpoint"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	cookie, err := r.Cookie("tindra_session")
	if err == nil {
		out, err := storage.EndSession(r.Context(), ro.pool, cookie.Value, body.PushEndpoint)
		if err != nil {
			slog.Error("logout", "err", err)
		}
		if out.Ended {
			storage.WriteAuditLog(ro.pool, storage.AuditEntry{
				EventType: "auth.logout",
				ActorID:   &out.UserID,
				IP:        r.RemoteAddr,
			})
		}
		if out.DeviceID != "" {
			storage.WriteAuditLog(ro.pool, storage.AuditEntry{
				EventType: "push_device.removed",
				ActorID:   &out.UserID,
				TargetID:  &out.DeviceID,
				IP:        r.RemoteAddr,
			})
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "tindra_session",
		Value:    "",
		MaxAge:   -1,
		Path:     "/",
		HttpOnly: true,
		Secure:   ro.cookieSecure,
		SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusOK)
}
