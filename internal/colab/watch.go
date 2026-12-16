package colab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// WatchOptions configures `RunWatch` polling, rendering, and output modes.
type WatchOptions struct {
	Interval     time.Duration
	Live         bool
	LiveInterval time.Duration
	Once         bool
	JSON         bool
	EventsOnly   bool
	Color        bool
	Verbose      bool
	Width        int
	WidthFn      func() int
	IsTTY        bool
	Out          io.Writer
	SnapshotFn   func(ctx context.Context, live bool) Snapshot
}

type watchJSONRecord struct {
	Type         string      `json:"type"`
	TimestampUTC string      `json:"timestamp_utc"`
	Snapshot     *Snapshot   `json:"snapshot,omitempty"`
	Event        *WatchEvent `json:"event,omitempty"`
}

func slotSortKey(name string) (int, int, string) {
	if name == "default" {
		return 0, 0, ""
	}
	if strings.HasPrefix(name, "slot") {
		if n, parseErr := strconv.Atoi(strings.TrimPrefix(name, "slot")); parseErr == nil {
			return 1, n, name
		}
	}
	return 2, 0, name
}

func compareSlots(a string, b string) bool {
	ca, na, sa := slotSortKey(a)
	cb, nb, sb := slotSortKey(b)
	if ca != cb {
		return ca < cb
	}
	if na != nb {
		return na < nb
	}
	return sa < sb
}

func gpuMeaningfullyUpdated(prev GPURental, curr GPURental) bool {
	if prev.Running != curr.Running {
		return true
	}
	if prev.Load.Status != curr.Load.Status {
		return true
	}
	if prev.Load.GPUUtilPct != nil && curr.Load.GPUUtilPct != nil {
		if math.Abs(*curr.Load.GPUUtilPct-*prev.Load.GPUUtilPct) >= 25.0 {
			return true
		}
	}
	return false
}

func describeGPUChange(prev GPURental, curr GPURental) string {
	var reasons []string
	if prev.Load.Status != curr.Load.Status {
		reasons = append(reasons, fmt.Sprintf("load %s -> %s", prev.Load.Status, curr.Load.Status))
	}
	if prev.Running != curr.Running {
		reasons = append(reasons, fmt.Sprintf("running %s -> %s", prev.Running, curr.Running))
	}
	if prev.Load.GPUUtilPct != nil && curr.Load.GPUUtilPct != nil {
		if math.Abs(*curr.Load.GPUUtilPct-*prev.Load.GPUUtilPct) >= 25.0 {
			reasons = append(reasons, fmt.Sprintf("util %.0f%% -> %.0f%%", *prev.Load.GPUUtilPct, *curr.Load.GPUUtilPct))
		}
	}
	if len(reasons) == 0 {
		return fmt.Sprintf("%s updated", shortGPUBadgeName(curr.GPUType))
	}
	return fmt.Sprintf("%s %s", shortGPUBadgeName(curr.GPUType), strings.Join(reasons, ", "))
}

// DiffSnapshots computes deterministic state-transition events between two snapshots.
func DiffSnapshots(prev Snapshot, curr Snapshot, now time.Time) []WatchEvent {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ts := now.UTC().Format(time.RFC3339)

	prevSlots := make(map[string]SlotInfo, len(prev.Slots))
	currSlots := make(map[string]SlotInfo, len(curr.Slots))
	allSlotNamesMap := make(map[string]bool)
	for _, s := range prev.Slots {
		prevSlots[s.Slot] = s
		allSlotNamesMap[s.Slot] = true
	}
	for _, s := range curr.Slots {
		currSlots[s.Slot] = s
		allSlotNamesMap[s.Slot] = true
	}

	slotNames := make([]string, 0, len(allSlotNamesMap))
	for name := range allSlotNamesMap {
		slotNames = append(slotNames, name)
	}
	sort.Slice(slotNames, func(i int, j int) bool {
		return compareSlots(slotNames[i], slotNames[j])
	})

	var events []WatchEvent
	for _, name := range slotNames {
		pSlot, hasPrev := prevSlots[name]
		cSlot, hasCurr := currSlots[name]
		switch {
		case !hasPrev && hasCurr:
			events = append(events, WatchEvent{
				TimestampUTC: ts,
				EventType:    "SLOT_ADDED",
				Slot:         name,
				Summary:      fmt.Sprintf("slot %s added (%s)", name, cSlot.AuthStatus),
				Details: map[string]any{
					"auth_status": cSlot.AuthStatus,
				},
			})
		case hasPrev && !hasCurr:
			events = append(events, WatchEvent{
				TimestampUTC: ts,
				EventType:    "SLOT_REMOVED",
				Slot:         name,
				Summary:      fmt.Sprintf("slot %s removed", name),
			})
		case hasPrev && hasCurr && pSlot.AuthStatus != cSlot.AuthStatus:
			events = append(events, WatchEvent{
				TimestampUTC: ts,
				EventType:    "SLOT_AUTH_CHANGED",
				Slot:         name,
				Summary:      fmt.Sprintf("auth %s -> %s", pSlot.AuthStatus, cSlot.AuthStatus),
				Details: map[string]any{
					"from": pSlot.AuthStatus,
					"to":   cSlot.AuthStatus,
				},
			})
		}
	}

	prevGPUs := make(map[string]GPURental)
	currGPUs := make(map[string]GPURental)
	allGPUKeysMap := make(map[string]bool)
	for _, s := range prev.Slots {
		for _, g := range s.GPUs {
			if !g.IsActiveGPU() {
				continue
			}
			k := g.StableKey()
			prevGPUs[k] = g
			allGPUKeysMap[k] = true
		}
	}
	for _, s := range curr.Slots {
		for _, g := range s.GPUs {
			if !g.IsActiveGPU() {
				continue
			}
			k := g.StableKey()
			currGPUs[k] = g
			allGPUKeysMap[k] = true
		}
	}

	gpuKeys := make([]string, 0, len(allGPUKeysMap))
	for k := range allGPUKeysMap {
		gpuKeys = append(gpuKeys, k)
	}
	sort.Strings(gpuKeys)

	for _, k := range gpuKeys {
		pGPU, hasPrev := prevGPUs[k]
		cGPU, hasCurr := currGPUs[k]
		switch {
		case !hasPrev && hasCurr:
			evType := "GPU_RENTED"
			summary := fmt.Sprintf("rented %s (%s)", shortGPUBadgeName(cGPU.GPUType), cGPU.SessionName)
			if cGPU.IsForeign {
				evType = "FOREIGN_GPU_DETECTED"
				summary = fmt.Sprintf("foreign %s runtime detected (%s)", shortGPUBadgeName(cGPU.GPUType), cGPU.SessionName)
			}
			events = append(events, WatchEvent{
				TimestampUTC: ts,
				EventType:    evType,
				Slot:         cGPU.Slot,
				Summary:      summary,
				GPUType:      cGPU.GPUType,
				SessionName:  cGPU.SessionName,
				EndpointID:   cGPU.EndpointID,
			})
		case hasPrev && !hasCurr:
			if prev.LiveProbed && !curr.LiveProbed && (pGPU.Source == "cloud" || pGPU.IsForeign) {
				continue
			}
			evType := "GPU_RELEASED"
			summary := fmt.Sprintf("released %s (%s)", shortGPUBadgeName(pGPU.GPUType), pGPU.SessionName)
			if pGPU.IsForeign {
				evType = "FOREIGN_GPU_CLEARED"
				summary = fmt.Sprintf("foreign %s runtime cleared (%s)", shortGPUBadgeName(pGPU.GPUType), pGPU.SessionName)
			}
			events = append(events, WatchEvent{
				TimestampUTC: ts,
				EventType:    evType,
				Slot:         pGPU.Slot,
				Summary:      summary,
				GPUType:      pGPU.GPUType,
				SessionName:  pGPU.SessionName,
				EndpointID:   pGPU.EndpointID,
			})
		case hasPrev && hasCurr:
			if !pGPU.IsForeign && cGPU.IsForeign {
				events = append(events, WatchEvent{
					TimestampUTC: ts,
					EventType:    "FOREIGN_GPU_DETECTED",
					Slot:         cGPU.Slot,
					Summary:      fmt.Sprintf("foreign %s runtime detected (%s)", shortGPUBadgeName(cGPU.GPUType), cGPU.SessionName),
					GPUType:      cGPU.GPUType,
					SessionName:  cGPU.SessionName,
					EndpointID:   cGPU.EndpointID,
				})
			} else if pGPU.IsForeign && !cGPU.IsForeign {
				events = append(events, WatchEvent{
					TimestampUTC: ts,
					EventType:    "FOREIGN_GPU_CLEARED",
					Slot:         cGPU.Slot,
					Summary:      fmt.Sprintf("foreign %s runtime cleared (%s)", shortGPUBadgeName(cGPU.GPUType), cGPU.SessionName),
					GPUType:      cGPU.GPUType,
					SessionName:  cGPU.SessionName,
					EndpointID:   cGPU.EndpointID,
				})
			}
			if gpuMeaningfullyUpdated(pGPU, cGPU) {
				events = append(events, WatchEvent{
					TimestampUTC: ts,
					EventType:    "GPU_UPDATED",
					Slot:         cGPU.Slot,
					Summary:      describeGPUChange(pGPU, cGPU),
					GPUType:      cGPU.GPUType,
					SessionName:  cGPU.SessionName,
					EndpointID:   cGPU.EndpointID,
				})
			}
		}
	}

	sort.SliceStable(events, func(i int, j int) bool {
		if events[i].Slot != events[j].Slot {
			return compareSlots(events[i].Slot, events[j].Slot)
		}
		if events[i].EventType != events[j].EventType {
			return events[i].EventType < events[j].EventType
		}
		if events[i].SessionName != events[j].SessionName {
			return events[i].SessionName < events[j].SessionName
		}
		return events[i].EndpointID < events[j].EndpointID
	})

	return events
}

func writeWatchJSONRecord(w io.Writer, kind string, ts string, snap *Snapshot, ev *WatchEvent) error {
	rec := watchJSONRecord{
		Type:         kind,
		TimestampUTC: ts,
		Snapshot:     snap,
		Event:        ev,
	}
	raw, marshalErr := json.Marshal(rec)
	if marshalErr != nil {
		return marshalErr
	}
	var generic any
	if unmarshalErr := json.Unmarshal(raw, &generic); unmarshalErr != nil {
		return unmarshalErr
	}
	scrubbed := ScrubSecrets(generic)
	cleanBytes, cleanErr := json.Marshal(scrubbed)
	if cleanErr != nil {
		return cleanErr
	}
	cleanBytes = append(cleanBytes, '\n')
	_, writeErr := w.Write(cleanBytes)
	return writeErr
}

// RunWatch runs the cross-platform Colab slot & GPU watch loop until cancelled or `--once` completes.
func RunWatch(ctx context.Context, opts WatchOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.SnapshotFn == nil {
		return fmt.Errorf("colab watch: SnapshotFn is required")
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultWatchInterval
	}
	if opts.LiveInterval <= 0 {
		opts.LiveInterval = 60 * time.Second
	}

	resolveWidth := func() int {
		if opts.Width > 0 {
			return opts.Width
		}
		if opts.WidthFn != nil {
			if w := opts.WidthFn(); w > 0 {
				return w
			}
		}
		return opts.Width
	}

	if opts.Once {
		snap := opts.SnapshotFn(ctx, opts.Live)
		if opts.EventsOnly {
			return nil
		}
		if opts.JSON {
			return writeWatchJSONRecord(opts.Out, "snapshot", snap.GeneratedAtUTC, &snap, nil)
		}
		_, writeErr := io.WriteString(opts.Out, RenderFullWithOptions(snap, RenderOptions{
			Width:   resolveWidth(),
			Color:   opts.Color,
			Verbose: opts.Verbose,
		}))
		return writeErr
	}

	useAltScreen := opts.IsTTY && !opts.Once && !opts.JSON && !opts.EventsOnly
	if useAltScreen {
		if _, enterErr := io.WriteString(opts.Out, "\x1b[?1049h\x1b[?25l"); enterErr != nil {
			return enterErr
		}
		defer fmt.Fprint(opts.Out, "\x1b[?25h\x1b[?1049l")
	}

	prev := opts.SnapshotFn(ctx, opts.Live)
	lastLive := time.Now()
	if ctx.Err() != nil {
		return nil
	}
	var lastLiveSnap *Snapshot
	if prev.LiveProbed {
		snapCopy := prev
		lastLiveSnap = &snapCopy
	}

	if opts.JSON {
		if !opts.EventsOnly {
			if recErr := writeWatchJSONRecord(opts.Out, "snapshot", prev.GeneratedAtUTC, &prev, nil); recErr != nil {
				return recErr
			}
		}
	} else if !opts.EventsOnly {
		if useAltScreen {
			fmt.Fprint(opts.Out, "\x1b[2J\x1b[H")
		}
		if _, writeErr := io.WriteString(opts.Out, RenderWatchScreenWithOptions(prev, nil, opts.Live, RenderOptions{
			Width:   resolveWidth(),
			Color:   opts.Color,
			Verbose: opts.Verbose,
		})); writeErr != nil {
			return writeErr
		}
	}

	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()

	var recentEvents []WatchEvent
	for {
		select {
		case <-ctx.Done():
			return nil
		case tickTime := <-ticker.C:
			doLive := false
			if opts.Live && tickTime.Sub(lastLive) >= opts.LiveInterval {
				doLive = true
				lastLive = tickTime
			}
			curr := opts.SnapshotFn(ctx, doLive)
			if ctx.Err() != nil {
				return nil
			}
			if curr.LiveProbed {
				if lastLiveSnap != nil && snapshotHasProbeErrors(curr) {
					curr = overlayLastLiveSnapshot(curr, *lastLiveSnap)
				}
				snapCopy := curr
				lastLiveSnap = &snapCopy
			} else if opts.Live && lastLiveSnap != nil {
				curr = overlayLastLiveSnapshot(curr, *lastLiveSnap)
			}
			diff := DiffSnapshots(prev, curr, tickTime.UTC())
			if len(diff) > 0 {
				recentEvents = append(recentEvents, diff...)
				if len(recentEvents) > 50 {
					recentEvents = recentEvents[len(recentEvents)-50:]
				}
			}

			switch {
			case opts.JSON:
				if !opts.EventsOnly {
					if recErr := writeWatchJSONRecord(opts.Out, "snapshot", curr.GeneratedAtUTC, &curr, nil); recErr != nil {
						return recErr
					}
				}
				for i := range diff {
					ev := diff[i]
					if evErr := writeWatchJSONRecord(opts.Out, "event", ev.TimestampUTC, nil, &ev); evErr != nil {
						return evErr
					}
				}
			case opts.EventsOnly:
				for _, ev := range diff {
					if _, lineErr := io.WriteString(opts.Out, RenderEventLine(ev, opts.Color)+"\n"); lineErr != nil {
						return lineErr
					}
				}
			default:
				if useAltScreen {
					fmt.Fprint(opts.Out, "\x1b[2J\x1b[H")
				}
				if _, screenErr := io.WriteString(opts.Out, RenderWatchScreenWithOptions(curr, recentEvents, opts.Live, RenderOptions{
					Width:   resolveWidth(),
					Color:   opts.Color,
					Verbose: opts.Verbose,
				})); screenErr != nil {
					return screenErr
				}
			}
			prev = curr
		}
	}
}

func snapshotHasProbeErrors(s Snapshot) bool {
	for _, slot := range s.Slots {
		if slot.AuthStatus == "ready" && slot.ProbeError != "" {
			return true
		}
	}
	return false
}

func overlayLastLiveSnapshot(passive Snapshot, lastLive Snapshot) Snapshot {
	liveBySlot := make(map[string]SlotInfo, len(lastLive.Slots))
	for _, s := range lastLive.Slots {
		liveBySlot[s.Slot] = s
	}

	out := passive
	out.Slots = make([]SlotInfo, len(passive.Slots))
	copy(out.Slots, passive.Slots)

	readySlots := make(map[string]bool, len(out.Slots))
	carriedForeign := make(map[string]bool)

	for i := range out.Slots {
		slot := &out.Slots[i]
		if slot.AuthStatus == "ready" {
			readySlots[slot.Slot] = true
		}
		liveSlot, ok := liveBySlot[slot.Slot]
		if !ok || slot.AuthStatus != "ready" {
			continue
		}
		hasErrFor := func(kind string) bool {
			if !passive.LiveProbed {
				return true
			}
			if slot.ProbeError == "" {
				return false
			}
			if strings.Contains(slot.ProbeError, kind+":") {
				return true
			}
			return !strings.Contains(slot.ProbeError, "whoami:") &&
				!strings.Contains(slot.ProbeError, "usage:") &&
				!strings.Contains(slot.ProbeError, "sessions:")
		}
		if hasErrFor("whoami") && slot.Email == "" && liveSlot.Email != "" {
			slot.Email = liveSlot.Email
			slot.EmailSource = liveSlot.EmailSource
			if slot.Account == nil && liveSlot.Account != nil {
				accCopy := *liveSlot.Account
				slot.Account = &accCopy
			}
		}
		if hasErrFor("usage") && slot.Usage.BalanceUnits == nil && liveSlot.Usage.BalanceUnits != nil {
			slot.Usage = liveSlot.Usage
		}
		if !passive.LiveProbed && slot.ProbeError == "" && liveSlot.ProbeError != "" {
			slot.ProbeError = liveSlot.ProbeError
		}
		if !hasErrFor("sessions") {
			continue
		}

		gpus := make([]GPURental, len(slot.GPUs))
		copy(gpus, slot.GPUs)
		byEndpoint := make(map[string]int, len(gpus))
		bySession := make(map[string]int, len(gpus))
		for idx, g := range gpus {
			if g.EndpointID != "" {
				byEndpoint[g.EndpointID] = idx
			}
			if g.SessionName != "" && g.SessionName != "?" {
				bySession[g.SessionName] = idx
			}
		}
		for _, lg := range liveSlot.GPUs {
			if strings.EqualFold(strings.TrimSpace(lg.Source), "ledger_only") {
				continue
			}
			matchIdx := -1
			if lg.EndpointID != "" {
				if idx, found := byEndpoint[lg.EndpointID]; found {
					matchIdx = idx
				}
			}
			if matchIdx < 0 && lg.SessionName != "" && lg.SessionName != "?" {
				if idx, found := bySession[lg.SessionName]; found {
					matchIdx = idx
				}
			}
			if matchIdx >= 0 {
				if lg.Source == "both" || lg.Source == "cloud" {
					gpus[matchIdx].Source = "both"
				}
				continue
			}
			if lg.Source == "cloud" {
				gpus = append(gpus, lg)
				if lg.IsForeign {
					carriedForeign[lg.Slot+"::"+lg.SessionName] = true
				}
			}
		}
		slot.GPUs = gpus
	}

	alerts := make([]AlertItem, 0, len(passive.Alerts)+len(lastLive.Alerts))
	seenAlerts := make(map[string]bool, len(passive.Alerts))
	for _, a := range passive.Alerts {
		alerts = append(alerts, a)
		seenAlerts[a.Code+"|"+a.Slot+"|"+a.SessionName+"|"+a.Message] = true
	}
	for _, la := range lastLive.Alerts {
		if la.Code != "foreign_gpu" && la.Code != "probe_error" {
			continue
		}
		if la.Slot != "" && !readySlots[la.Slot] {
			continue
		}
		if la.Code == "foreign_gpu" && !carriedForeign[la.Slot+"::"+la.SessionName] {
			continue
		}
		key := la.Code + "|" + la.Slot + "|" + la.SessionName + "|" + la.Message
		if !seenAlerts[key] {
			alerts = append(alerts, la)
			seenAlerts[key] = true
		}
	}
	out.Alerts = alerts
	rebindAccountsOnSnapshot(&out)
	out.Summary = out.ComputeSummary()
	return out
}
