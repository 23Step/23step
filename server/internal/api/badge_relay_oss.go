//go:build !ee

package api

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/23Step/23step/server/internal/tenant"
)

type badgeRelayFields struct{}

type relayBadgePushResponse struct {
	ID          string `json:"id"`
	BadgeURL    string `json:"badge_url"`
	RedirectURL string `json:"redirect_url"`
	TargetURL   string `json:"target_url"`
}

func (s *Server) initBadgeRelay(cfg Config) {
	if strings.TrimSpace(cfg.BadgeRelayKey) != "" {
		log.Printf("23step OSS (AGPL-3.0): Cloud Badge Relay disabled — requires the -tags ee binary (ghcr.io/23step/23step-ee) and an active Enterprise license; direct CodeStamp SVG badges remain enabled.")
	}
}

func (s *Server) hasBadgeRelay() bool                                          { return false }
func (s *Server) showBadgeRelayCard() bool                                     { return false }
func (s *Server) canMintBadgeRelay(_ context.Context, _ tenant.Principal) bool { return false }

func (s *Server) listRelayKeys(w http.ResponseWriter, r *http.Request) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) postRelayKey(w http.ResponseWriter, r *http.Request) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) updateRelayKeyBaseURL(w http.ResponseWriter, r *http.Request) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) revokeRelayKey(w http.ResponseWriter, r *http.Request) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) upsertRelayBadge(w http.ResponseWriter, r *http.Request) {
	writeErr(w, http.StatusNotImplemented, "Cloud Badge Relay is available in 23step Enterprise (see https://23step.com/pricing)")
}
func (s *Server) serveRelayedBadgeSVG(w http.ResponseWriter, r *http.Request) {
	writeErr(w, http.StatusNotImplemented, "Cloud Badge Relay is available in 23step Enterprise (see https://23step.com/pricing)")
}
func (s *Server) redirectRelayedBadge(w http.ResponseWriter, r *http.Request) {
	writeErr(w, http.StatusNotImplemented, "Cloud Badge Relay is available in 23step Enterprise (see https://23step.com/pricing)")
}
func (s *Server) ensureRelayedReplayBadge(_ context.Context, _ string) (relayBadgePushResponse, bool) {
	return relayBadgePushResponse{}, false
}
func (s *Server) relayLastLookBadgeAsync(_, _ string) {}
