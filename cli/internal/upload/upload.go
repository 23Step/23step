// Package upload sends frames with bounded concurrency and a disk retry queue.
// Object order is the server's seq order, not the order uploads finish.
package upload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/23Step/23step-client/cli/internal/client"
	"github.com/23Step/23step-client/cli/internal/contract"
)

// Item is one captured frame waiting to be uploaded.
type Item struct {
	Frame contract.Frame
	PNG   []byte
	Thumb []byte
}

type diskDoc struct {
	Frame contract.Frame `json:"frame"`
}

// Uploader keeps at most Workers PUTs in flight.
type Uploader struct {
	Client   *client.Client
	RunID    string
	Dir      string
	Workers  int
	Attempts int
	Backoff  time.Duration

	mem chan Item
	sem chan struct{}

	mu       sync.Mutex
	inflight map[int]bool
	nextTry  map[int]time.Time
	ready    map[int]chan struct{}
	uploaded int
	failed   int

	wg        sync.WaitGroup
	done      chan struct{}
	memClosed bool
	rejected  bool
}

// New starts the dispatcher. dir is the on-disk retry queue for this run.
func New(c *client.Client, runID, dir string) (*Uploader, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	u := &Uploader{
		Client:   c,
		RunID:    runID,
		Dir:      dir,
		Workers:  4,
		Attempts: 5,
		Backoff:  150 * time.Millisecond,
		mem:      make(chan Item, 32),
		sem:      make(chan struct{}, 4),
		inflight: map[int]bool{},
		nextTry:  map[int]time.Time{},
		ready:    map[int]chan struct{}{},
		done:     make(chan struct{}),
	}
	go u.loop()
	return u, nil
}

// Stats is a point-in-time count.
type Stats struct {
	Uploaded int
	Failed   int
	Queued   int
}

func (u *Uploader) Stats() Stats {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := len(u.mem)
	entries, _ := os.ReadDir(u.Dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" {
			n++
		}
	}
	return Stats{Uploaded: u.uploaded, Failed: u.failed, Queued: n}
}

// Submit queues a frame. If the memory queue is full the frame is written to disk.
func (u *Uploader) Submit(it Item) {
	if it.Frame.Seq > 0 && it.Frame.IdenticalToSeq == 0 {
		u.mu.Lock()
		if _, exists := u.ready[it.Frame.Seq]; !exists {
			u.ready[it.Frame.Seq] = make(chan struct{})
		}
		u.mu.Unlock()
	}
	select {
	case u.mem <- it:
	default:
		if err := u.writeDisk(it); err != nil {
			log.Printf("queue seq=%d: %v", it.Frame.Seq, err)
			u.mu.Lock()
			u.failed++
			u.mu.Unlock()
		}
	}
}

// Rejected reports that the server refused the run, usually because it
// was already finalized. Further submits must not continue.
func (u *Uploader) Rejected() bool {
	if u == nil {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.rejected
}

func (u *Uploader) markRejected() {
	u.mu.Lock()
	u.rejected = true
	u.mu.Unlock()
}

// Drain waits until memory and disk are empty or ctx ends.
// Call it only after the last Submit. A second call retries disk items
// left behind when the first drain failed.
func (u *Uploader) Drain(ctx context.Context) error {
	u.mu.Lock()
	if !u.memClosed {
		close(u.mem)
		u.memClosed = true
	}
	u.mu.Unlock()
	select {
	case <-u.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		it, ok := u.popDisk()
		if !ok {
			return nil
		}
		if err := u.send(ctx, it); err != nil {
			u.mu.Lock()
			u.failed++
			u.mu.Unlock()
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

func (u *Uploader) loop() {
	defer close(u.done)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	open := true
	for {
		if !open {
			u.flushDisk()
			u.wg.Wait()
			return
		}
		select {
		case it, ok := <-u.mem:
			if !ok {
				open = false
				continue
			}
			if u.Rejected() {
				continue
			}
			u.spawn(it)
		case <-tick.C:
			if u.Rejected() {
				continue
			}
			if it, ok := u.popDisk(); ok {
				u.spawn(it)
			}
		}
	}
}

func (u *Uploader) flushDisk() {
	for {
		it, ok := u.popDisk()
		if !ok {
			return
		}
		u.spawn(it)
	}
}

func (u *Uploader) spawn(it Item) {
	if u.Rejected() {
		return
	}
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := u.waitCanonical(ctx, it.Frame.IdenticalToSeq); err != nil {
			log.Printf("upload seq=%d wait canonical=%d: %v", it.Frame.Seq, it.Frame.IdenticalToSeq, err)
			u.mu.Lock()
			u.failed++
			u.mu.Unlock()
			return
		}
		u.sem <- struct{}{}
		defer func() { <-u.sem }()
		if err := u.send(ctx, it); err != nil {
			log.Printf("upload seq=%d failed: %v", it.Frame.Seq, err)
			u.mu.Lock()
			u.failed++
			u.mu.Unlock()
		}
	}()
}

func (u *Uploader) waitCanonical(ctx context.Context, targetSeq int) error {
	if targetSeq <= 0 {
		return nil
	}
	u.mu.Lock()
	ch := u.ready[targetSeq]
	u.mu.Unlock()
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (u *Uploader) markReady(seq int) {
	if seq <= 0 {
		return
	}
	u.mu.Lock()
	if ch, ok := u.ready[seq]; ok {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	u.mu.Unlock()
}

func (u *Uploader) send(ctx context.Context, it Item) error {
	var last error
	for attempt := 1; attempt <= u.Attempts; attempt++ {
		if attempt > 1 && u.Backoff > 0 {
			d := u.Backoff << (attempt - 2)
			if d > 5*time.Second {
				d = 5 * time.Second
			}
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				last = ctx.Err()
				u.writeDisk(it)
				return last
			case <-t.C:
			}
		}
		if u.Rejected() {
			return client.ErrFinalized
		}
		up, err := u.Client.PostFrame(ctx, u.RunID, it.Frame)
		if err != nil {
			last = err
			if errors.Is(err, client.ErrFinalized) {
				u.markRejected()
				return err
			}
			if errors.Is(err, client.ErrUnauthorized) {
				break
			}
			continue
		}
		if !up.Deduplicated && up.UploadURL != "" {
			thumb := it.Thumb
			if len(thumb) == 0 && len(it.PNG) > 0 && up.ThumbUploadURL != "" {
				if generated, gerr := contract.EncodeThumbnail(it.PNG); gerr == nil {
					thumb = generated
					it.Thumb = generated
				}
			}
			var thumbWG sync.WaitGroup
			if up.ThumbUploadURL != "" && len(thumb) > 0 {
				thumbWG.Add(1)
				go func(url string, data []byte) {
					defer thumbWG.Done()
					if terr := client.PutThumb(ctx, u.Client.HTTP, url, data); terr != nil {
						log.Printf("upload thumb seq=%d: %v", it.Frame.Seq, terr)
					}
				}(up.ThumbUploadURL, thumb)
			}
			putErr := client.PutImage(ctx, u.Client.HTTP, up.UploadURL, it.PNG)
			thumbWG.Wait()
			if putErr != nil {
				last = putErr
				continue
			}
		}
		u.deleteDisk(it.Frame.Seq)
		u.markReady(it.Frame.Seq)
		u.mu.Lock()
		u.uploaded++
		u.mu.Unlock()
		log.Printf("uploaded seq=%d", it.Frame.Seq)
		return nil
	}
	u.mu.Lock()
	u.nextTry[it.Frame.Seq] = time.Now().Add(time.Second)
	u.inflight[it.Frame.Seq] = false
	u.mu.Unlock()
	if err := u.writeDisk(it); err != nil {
		log.Printf("spill seq=%d: %v", it.Frame.Seq, err)
	}
	if last == nil {
		last = fmt.Errorf("upload failed")
	}
	return last
}

func (u *Uploader) writeDisk(it Item) error {
	if err := os.MkdirAll(u.Dir, 0o700); err != nil {
		return err
	}
	base := filepath.Join(u.Dir, fmt.Sprintf("%06d", it.Frame.Seq))
	if len(it.PNG) > 0 {
		pngPath := base + ".png"
		if err := writeAtomic(pngPath, it.PNG); err != nil {
			return err
		}
	}
	if len(it.Thumb) > 0 {
		if err := writeAtomic(base+".thumb.jpg", it.Thumb); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(diskDoc{Frame: it.Frame})
	if err != nil {
		return err
	}
	if err := writeAtomic(base+".json", raw); err != nil {
		return err
	}
	u.mu.Lock()
	u.inflight[it.Frame.Seq] = false
	u.mu.Unlock()
	return nil
}

func (u *Uploader) popDisk() (Item, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	entries, err := os.ReadDir(u.Dir)
	if err != nil {
		return Item{}, false
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(u.Dir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var doc diskDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		if u.inflight[doc.Frame.Seq] || time.Now().Before(u.nextTry[doc.Frame.Seq]) {
			continue
		}
		var png, thumb []byte
		if doc.Frame.IdenticalToSeq == 0 {
			png, err = os.ReadFile(filepath.Join(u.Dir, fmt.Sprintf("%06d.png", doc.Frame.Seq)))
			if err != nil {
				continue
			}
			thumb, _ = os.ReadFile(filepath.Join(u.Dir, fmt.Sprintf("%06d.thumb.jpg", doc.Frame.Seq)))
		}
		u.inflight[doc.Frame.Seq] = true
		return Item{Frame: doc.Frame, PNG: png, Thumb: thumb}, true
	}
	return Item{}, false
}

func (u *Uploader) deleteDisk(seq int) {
	base := filepath.Join(u.Dir, fmt.Sprintf("%06d", seq))
	_ = os.Remove(base + ".json")
	_ = os.Remove(base + ".png")
	_ = os.Remove(base + ".thumb.jpg")
	u.mu.Lock()
	delete(u.inflight, seq)
	u.mu.Unlock()
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
