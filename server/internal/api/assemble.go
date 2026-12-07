package api

import (
	"encoding/json"
	"sort"

	"github.com/23Step/23step/cli/pkg/contract"
)

func assemble(run contract.Run, blobs [][]byte, finalized bool) (contract.Manifest, error) {
	frames := make([]contract.StoredFrame, 0, len(blobs))
	seqs := make([]int, 0, len(blobs))
	for _, b := range blobs {
		var f contract.StoredFrame
		if err := json.Unmarshal(b, &f); err != nil {
			return contract.Manifest{}, err
		}
		frames = append(frames, f)
		if f.Branch == "" || f.Branch == "main" {
			seqs = append(seqs, f.Seq)
		}
	}
	sort.Slice(frames, func(i, j int) bool {
		if frames[i].Branch != frames[j].Branch {
			return frames[i].Branch < frames[j].Branch
		}
		return frames[i].Seq < frames[j].Seq
	})
	host := run.Hostname
	if host == "" {
		for _, f := range frames {
			if f.Hostname != "" {
				host = f.Hostname
				break
			}
		}
	}
	return contract.Manifest{
		RunID:      run.RunID,
		RunName:    run.RunName,
		Hostname:   host,
		ScreenW:    run.ScreenW,
		ScreenH:    run.ScreenH,
		Scale:      run.Scale,
		CreatedAt:  run.CreatedAt,
		Finalized:  finalized,
		Source:     run.Source,
		FrameCount: len(frames),
		Frames:     frames,
		Gaps:       contract.Gaps(seqs),
	}, nil
}
