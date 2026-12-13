package tenant

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

const liveNotifyChannel = "step23_live"

// LiveNotification is a compact cross-instance event delivered over PostgreSQL
// LISTEN/NOTIFY so Cloud Run replicas receive live SSE updates and API key
// cache invalidations immediately without high-frequency DB polling.
type LiveNotification struct {
	Source   string `json:"src,omitempty"`
	OrgID    string `json:"org,omitempty"`
	Kind     string `json:"kind"`
	RunID    string `json:"run,omitempty"`
	TargetID string `json:"tid,omitempty"`
	KeyID    string `json:"key,omitempty"`
	Email    string `json:"email,omitempty"`
}

// NotifyLive publishes a compact event on the PostgreSQL live notification
// channel. It is a no-op on SQLite.
func (d *DB) NotifyLive(ctx context.Context, msg LiveNotification) error {
	if d == nil || !d.postgres || msg.Kind == "" {
		return nil
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = d.sql.ExecContext(ctx, `SELECT pg_notify($1, $2)`, liveNotifyChannel, string(raw))
	return err
}

func (d *DB) notifyKeyInvalidation(orgID, keyID, email string) {
	if d == nil || !d.postgres {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = d.NotifyLive(ctx, LiveNotification{
			OrgID: orgID,
			Kind:  "key_invalidate",
			KeyID: keyID,
			Email: email,
		})
	}()
}

// ListenLive maintains a dedicated pgx connection subscribed to step23_live
// until ctx is cancelled, invoking onEvent for each live event and onHealthy
// whenever listener connectivity changes. On SQLite it returns immediately.
func (d *DB) ListenLive(ctx context.Context, onEvent func(LiveNotification), onHealthy func(bool)) {
	if d == nil || !d.postgres || d.dsn == "" {
		return
	}
	setHealthy := func(ok bool) {
		if onHealthy != nil {
			onHealthy(ok)
		}
	}
	defer setHealthy(false)

	backoff := time.Second
	const maxBackoff = 15 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		err := d.listenLiveOnce(ctx, onEvent, setHealthy, &backoff)
		setHealthy(false)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("pg live listener reconnecting after error: %v", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (d *DB) listenLiveOnce(ctx context.Context, onEvent func(LiveNotification), setHealthy func(bool), backoff *time.Duration) error {
	connCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, err := pgx.Connect(connCtx, d.dsn)
	cancel()
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = conn.Close(closeCtx)
		closeCancel()
	}()

	listenCtx, listenCancel := context.WithTimeout(ctx, 5*time.Second)
	_, err = conn.Exec(listenCtx, `LISTEN `+liveNotifyChannel)
	listenCancel()
	if err != nil {
		return err
	}

	*backoff = time.Second
	setHealthy(true)

	for {
		waitCtx, waitCancel := context.WithTimeout(ctx, 45*time.Second)
		n, err := conn.WaitForNotification(waitCtx)
		waitCancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// Timeout waiting for notification: ping to verify the connection is still alive.
			if waitCtx.Err() == context.DeadlineExceeded {
				pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
				perr := conn.Ping(pingCtx)
				pingCancel()
				if perr != nil {
					return perr
				}
				continue
			}
			return err
		}
		if n == nil || n.Payload == "" {
			continue
		}
		var msg LiveNotification
		if json.Unmarshal([]byte(n.Payload), &msg) != nil {
			continue
		}
		if msg.Kind == "key_invalidate" {
			if msg.KeyID != "" {
				d.keyCache.invalidateByKeyID(msg.KeyID)
			} else if msg.Email != "" {
				d.keyCache.invalidateByOrgEmail(msg.OrgID, msg.Email)
			} else if msg.OrgID != "" {
				d.keyCache.invalidateByOrg(msg.OrgID)
			}
			continue
		}
		if onEvent != nil {
			onEvent(msg)
		}
	}
}
