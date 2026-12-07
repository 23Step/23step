//go:build !ee

package api

import (
	"errors"
	"log"
	"net/http"
	"strings"
)

type ssoFields struct{}

func (s *Server) initSSO(cfg Config) error {
	if strings.TrimSpace(cfg.AuthProxyHeader) != "" && strings.TrimSpace(cfg.AuthProxyTrustedCIDRs) == "" {
		return errors.New("STEP23_AUTH_PROXY_TRUSTED_CIDRS is required when STEP23_AUTH_PROXY_HEADER is set (fail closed; Trusted Auth Proxy also requires 23step Enterprise)")
	}
	var configured []string
	if strings.TrimSpace(cfg.OIDCIssuer) != "" || strings.TrimSpace(cfg.OIDCClientID) != "" {
		configured = append(configured, "Generic OIDC")
	}
	if strings.TrimSpace(cfg.AuthProxyHeader) != "" {
		configured = append(configured, "Trusted Auth Proxy")
	}
	if strings.TrimSpace(cfg.MicrosoftClient) != "" {
		configured = append(configured, "Microsoft Entra ID")
	}
	if len(configured) > 0 {
		log.Printf("23step OSS (AGPL-3.0): %s disabled — Enterprise SSO requires the -tags ee binary (ghcr.io/23step/23step-ee) and a valid STEP23_LICENSE_KEY; local email/password auth remains enabled with unlimited seats.", strings.Join(configured, ", "))
	}
	return nil
}

func (s *Server) hasOIDCAuth() bool      { return false }
func (s *Server) hasAuthProxy() bool     { return false }
func (s *Server) hasMicrosoftAuth() bool { return false }
func (s *Server) oidcDisplayName() string {
	return "SSO"
}
func (s *Server) authProxyOrg() string { return "" }
func (s *Server) authProxyIdentity(_ *http.Request) (email, name string, ok bool) {
	return "", "", false
}

func (s *Server) authOIDCStart(w http.ResponseWriter, r *http.Request) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) authOIDCCallback(w http.ResponseWriter, r *http.Request) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) startGenericOIDC(w http.ResponseWriter, r *http.Request, _ string) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) authMicrosoftStart(w http.ResponseWriter, r *http.Request) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) authMicrosoftCallback(w http.ResponseWriter, r *http.Request) {
	s.ossCommercialUpgrade(w, r)
}
func (s *Server) startMicrosoftOAuth(w http.ResponseWriter, r *http.Request, _ string) {
	s.ossCommercialUpgrade(w, r)
}
