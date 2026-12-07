package api

import "github.com/23Step/23step/cli/pkg/contract"

// LiveHarnessLink aliases the shared open-source harness link payload from
// github.com/23Step/23step/cli/pkg/contract so Cloud and local `23step serve`
// share a single resolver implementation.
type LiveHarnessLink = contract.LiveHarnessLink

func resolveLiveHarnessLink(rawHarness, sessionID, conversationID, workspace string, isMine bool) LiveHarnessLink {
	return contract.ResolveLiveHarnessLink(rawHarness, sessionID, conversationID, workspace, isMine)
}

func cleanLocalWorkspacePath(raw string) string {
	return contract.CleanLocalWorkspacePath(raw)
}
