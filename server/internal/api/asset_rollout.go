package api

import (
	"bytes"
	"context"
	"time"
)

// inlineAssets reports whether pages should carry their CSS and scripts rather
// than link to them.
//
// A gradual rollout splits traffic per request, so a page from the new revision
// can send its asset requests to the old one, which may predate /app/assets/
// and, for a moment after a state change, may not know the new one's URL. The
// other direction needs no help: the new revision knows the old one's URL and
// relays its assets.
//
// Linking needs a fresh, published state saying that traffic is not split. The
// scripts publish a rollout before they split traffic and clear it after traffic
// has moved, so an unreadable, missing or outdated state means inline. The read
// is cached: see rolloutAt.
func (s *Server) inlineAssets(ctx context.Context, now time.Time) bool {
	if s.revisionTag == "" {
		return false // not a deployed revision
	}
	if s.rolloutDisabled() {
		return false // unified / pre-prod environment never splits traffic
	}
	if !s.serveApp {
		// The API and MCP services can read the state, but it follows
		// step23-app's traffic. Nothing checks that theirs matches it when a
		// deploy stops part way.
		return true
	}
	snap := s.rolloutAt(ctx, now)
	return !snap.fresh || !snap.state.published || snap.state.inProgress()
}

func (s *Server) inlineAssetsForRequest(ctx context.Context) bool {
	if s.revisionTag == "" {
		return false
	}
	if s.rolloutDisabled() {
		return false
	}
	if !s.serveApp {
		return true
	}
	snap := s.rolloutForRequest(ctx, true)
	return !snap.fresh || !snap.state.published || snap.state.inProgress()
}

// inlineAssetTags replaces every asset link in a finished page with the asset.
// The tags match only markup this package wrote: page data escapes "<".
func inlineAssetTags(page []byte) []byte {
	for _, sub := range inlineAssetSubs {
		page = bytes.ReplaceAll(page, sub.tag, sub.inline)
	}
	return page
}

type inlineAssetSub struct{ tag, inline []byte }

var inlineAssetSubs = []inlineAssetSub{
	{[]byte(stylesheetLink), []byte("<style>" + string(pageAssets["app.css"].raw) + "</style>")},
	{[]byte(stepScriptPreload), nil},
	{[]byte(navScript), []byte("<script>\n" + string(pageAssets["nav.js"].raw) + "</script>")},
	{[]byte(stepsPreviewScript), []byte("<script>\n" + string(pageAssets["runs.js"].raw) + "</script>")},
	{[]byte(stepScript), []byte("<script>\n" + string(pageAssets["step.js"].raw) + "</script>")},
	{[]byte(pluginCollabAssetScript), []byte("<script>\n" + string(pageAssets["plugin_collab.js"].raw) + "</script>")},
	{[]byte(supportChatScript), []byte("<script>\n" + string(pageAssets["support_chat.js"].raw) + "</script>")},
	{[]byte(onboardingWizardScript), []byte("<script>\n" + string(pageAssets["onboarding_wizard.js"].raw) + "</script>")},
}
