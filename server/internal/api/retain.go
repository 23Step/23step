package api

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

const retentionBatch = 50

// PurgeDue deletes steps that are strictly older than a confirmed retention
// period. A second call deletes nothing that the first call already removed.
func (s *Server) PurgeDue(ctx context.Context) (int, error) {
	orgs, err := s.accounts.ListRetentionOrgs(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, org := range orgs {
		n, err := s.purgeOrg(ctx, org, retentionBatch)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (s *Server) purgeOrg(ctx context.Context, org tenant.Org, batch int) (int, error) {
	now := time.Now()
	if !org.Paid() {
		if _, grace := org.GraceEnd(now); grace {
			return 0, nil
		}
	}
	if batch < 1 {
		batch = retentionBatch
	}
	s.sweepGC(ctx, org.ID)
	if _, qerr := s.accounts.PruneOldUserQuestions(ctx, org.ID, now.Add(-30*24*time.Hour).Unix()); qerr != nil {
		log.Printf("retention user_questions cleanup %s: %v", org.ID, qerr)
	}
	// Phase 1: Decoupled visual media purge (screenshots/thumbs/tiles/sheets expire earlier
	// while text metadata, commands, traces, MCP history, and Lore citations stay retained).
	for round := 0; round < 20; round++ {
		mediaRuns, merr := s.accounts.ListMediaExpiredRuns(ctx, org, now, batch)
		if merr != nil {
			log.Printf("retention media list %s: %v", org.ID, merr)
			break
		}
		if len(mediaRuns) == 0 {
			break
		}
		for _, run := range mediaRuns {
			if derr := s.store.DeleteRunMedia(ctx, run.ID); derr != nil {
				log.Printf("retention media cleanup %s: %v", run.ID, derr)
				continue
			}
			if uerr := s.accounts.MarkRunMediaPurged(ctx, org.ID, run.ID, now); uerr != nil {
				log.Printf("retention media mark %s: %v", run.ID, uerr)
				continue
			}
			s.evictRunCache(run.ID)
		}
	}

	// Phase 2: Full step/text deletion once the longer text retention deadline expires.
	total := 0
	for round := 0; round < 20; round++ {
		runs, err := s.accounts.ListExpiredRuns(ctx, org, now, batch)
		if err != nil {
			return total, err
		}
		if len(runs) == 0 {
			return total, nil
		}
		for _, run := range runs {
			if err := s.accounts.DeleteExpiredForOrg(ctx, org, run, now); err != nil {
				if errors.Is(err, tenant.ErrNotFound) {
					continue
				}
				return total, err
			}
			total++
			s.evictRunCache(run.ID)
			if err := s.store.DeleteTree(ctx, run.ID, run.ShareID); err != nil {
				log.Printf("retention cleanup %s: %v", run.ID, err)
				continue
			}
			if err := s.accounts.FinishCleanup(ctx, org.ID, run.ID); err != nil {
				log.Printf("retention gc %s: %v", run.ID, err)
			}
		}
	}
	return total, nil
}
