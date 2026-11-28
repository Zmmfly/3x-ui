package job

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service/outbound"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// EgressPoolProbeJob samples each node once per interval, including candidates
// for automatic groups whose country hasn't been discovered yet.
type EgressPoolProbeJob struct {
	ctx      context.Context
	running  sync.Mutex
	lastTags []string
}

func NewEgressPoolProbeJob(ctx context.Context) *EgressPoolProbeJob {
	return &EgressPoolProbeJob{ctx: ctx}
}

func (j *EgressPoolProbeJob) Run() {
	if j.ctx.Err() != nil || !j.running.TryLock() {
		return
	}
	defer j.running.Unlock()
	err := j.sample()
	if err != nil && j.ctx.Err() == nil && !errors.Is(err, outbound.ErrProbeBusy) {
		logger.Warning("egress pool probe: ", err)
	}
}

func liveProbeConfig() *xray.Config {
	process := service.XrayProcess()
	if process == nil || !process.IsRunning() {
		return nil
	}
	return process.GetConfig()
}

func (j *EgressPoolProbeJob) sample() error {
	cfg := liveProbeConfig()
	if cfg == nil {
		return nil
	}
	var pools service.EgressPoolService
	tags, err := pools.ProbeTags()
	if err != nil {
		return err
	}
	// A subscription can disappear between probes. Repair region membership
	// even when the last eligible node was deleted and no measurements remain.
	changed := !slices.Equal(tags, j.lastTags)
	if j.lastTags == nil && !changed {
		// A fresh installation with no pool has nothing to repair or write.
		previous, err := pools.Health()
		if err != nil {
			return err
		}
		changed = len(previous) > 0
	}
	if changed {
		if err := pools.ApplyHealth(nil); err != nil {
			return err
		}
	}
	j.lastTags = tags
	if j.lastTags == nil {
		j.lastTags = []string{}
	}
	if len(tags) == 0 {
		return nil
	}
	policy, err := pools.Policy()
	if err != nil {
		return err
	}
	health, err := pools.Health()
	if err != nil {
		return err
	}
	due := duePoolNodes(tags, health, time.Now(), time.Duration(policy.ProbeInterval)*time.Second)
	if len(due) == 0 {
		return nil
	}
	testURL, err := (&service.SettingService{}).GetXrayOutboundTestUrl()
	if err != nil {
		return err
	}

	// Use the running bridge credentials and all dialerProxy dependencies. A
	// subscription refresh can be in the database before its new core is ready.
	var configs []json.RawMessage
	if err := json.Unmarshal(cfg.OutboundConfigs, &configs); err != nil {
		return err
	}
	byTag := make(map[string]json.RawMessage, len(configs))
	for _, raw := range configs {
		var ob struct{ Tag string }
		if err := json.Unmarshal(raw, &ob); err != nil {
			return err
		}
		byTag[ob.Tag] = raw
	}
	var tester outbound.OutboundService
	updated := false
	for batch := range slices.Chunk(due, outbound.MaxProbeBatchSize) {
		if err := j.ctx.Err(); err != nil {
			return err
		}
		items := make([]json.RawMessage, 0, len(batch))
		for _, tag := range batch {
			if raw := byTag[tag]; raw != nil {
				items = append(items, raw)
			}
		}
		if len(items) == 0 {
			continue
		}
		raw, err := json.Marshal(items)
		if err != nil {
			return err
		}
		results, err := tester.ProbePoolOutbounds(j.ctx, string(raw), testURL, string(cfg.OutboundConfigs), cfg.DNSConfig)
		if err != nil {
			return err
		}
		// Discard observations made against a replaced runtime generation.
		current := liveProbeConfig()
		if current == nil || !bytes.Equal(current.OutboundConfigs, cfg.OutboundConfigs) {
			return nil
		}
		traffic, err := tester.GetOutboundsTraffic()
		if err != nil {
			return err
		}
		totals := poolTrafficTotals(traffic)
		now := time.Now().UnixMilli()
		samples := make([]model.OutboundHealth, 0, len(results))
		for _, result := range results {
			samples = append(samples, updatePoolHealth(health[result.Tag], result, now, totals[result.Tag]))
		}
		if err := j.ctx.Err(); err != nil {
			return err
		}
		if err := pools.ApplyHealth(samples); err != nil {
			return err
		}
		updated = true
	}
	if updated {
		// Apply the whole sweep together so a five-second probe interval does
		// not have to wait for the ordinary thirty-second reconciliation tick.
		(&service.XrayService{}).ApplyPendingRestart()
	}
	return nil
}

func poolTrafficTotals(traffic []*model.OutboundTraffics) map[string]int64 {
	totals := make(map[string]int64, len(traffic))
	for _, row := range traffic {
		tag := row.Tag
		if origin, ok := service.OutboundPoolMemberOrigin(tag); ok {
			tag = origin
		}
		// The original handler and each pool-specific handler have distinct
		// lifetime counters. Keep the combined value within the database bound.
		totals[tag] += min(max(0, row.Total), database.TrafficMax-totals[tag])
	}
	return totals
}

func duePoolNodes(tags []string, health map[string]model.OutboundHealth, now time.Time, interval time.Duration) []string {
	// Compare at the same second resolution as the configured interval. A
	// 20 ms response must not make a five-second interval miss the next tick.
	cutoff := now.Add(-interval).Unix()
	due := make([]string, 0, len(tags))
	for _, tag := range tags {
		if time.UnixMilli(health[tag].CheckedAt).Unix() <= cutoff {
			due = append(due, tag)
		}
	}
	// Oldest first prevents a slow or interrupted sweep from starving its tail.
	slices.SortFunc(due, func(a, b string) int {
		if order := cmp.Compare(health[a].CheckedAt, health[b].CheckedAt); order != 0 {
			return order
		}
		return strings.Compare(a, b)
	})
	return due
}

func updatePoolHealth(previous model.OutboundHealth, result *outbound.TestOutboundResult, now, totalBytes int64) model.OutboundHealth {
	next := previous
	next.Tag = result.Tag
	next.CheckedAt = now
	next.SampleCount++
	next.Healthy = result.Success && result.HTTPStatus >= 200 && result.HTTPStatus < 300

	// Use an ordinary mean during warm-up, then weight the most recent eight
	// probes. The same smoothing factor applies to success rate and RTT jitter.
	alpha := 1 / float64(min(next.SampleCount, 8))
	success := 0.0
	if next.Healthy {
		success = 1
		if previous.DelayMs > 0 {
			variation := math.Abs(float64(result.Delay - previous.DelayMs))
			next.JitterMs += alpha * (variation - next.JitterMs)
		}
		next.DelayMs = result.Delay
		if country, ipv4, ipv6 := result.Egress.Region(); country != "" {
			next.Country, next.IPv4, next.IPv6 = country, ipv4, ipv6
			next.GeoUpdatedAt = now
		}
	}
	next.Stability += alpha * (success - next.Stability)

	// Xray's normal accounting job already collects each outbound's real
	// transfer counters. Reset/wrap and the first sample establish a baseline.
	next.LoadBps = 0
	if previous.CheckedAt > 0 && now > previous.CheckedAt && totalBytes >= previous.TrafficBytes {
		next.LoadBps = float64(totalBytes-previous.TrafficBytes) * 1000 / float64(now-previous.CheckedAt)
	}
	next.TrafficBytes = totalBytes
	return next
}
