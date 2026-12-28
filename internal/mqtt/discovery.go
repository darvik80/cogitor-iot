package mqtt

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync"
	"time"

	"cogitor-iot/internal/protocol"
	"cogitor-iot/internal/services"
)

// External-plugin discovery on the rules bus. A plugin publishes a JSON
// envelope to {prefix}/commands/{slug}/_platform/{pluginID}/discovery and gets
// exactly one reply on {prefix}/events/{slug}/_platform/{pluginID}/discovery/reply.
// Both topics already sit inside the extplg_* ACL, so no new permission is
// needed. Requests run on a small worker pool with a bounded queue: a live
// catalog lookup waits for rpc-list over the air and must never stall the
// publishing client's read loop (handleCommand runs in OnPublished).
const (
	discoveryWorkers    = 2
	discoveryQueueSize  = 64
	discoveryRatePerSec = 10
	discoveryRateBurst  = 20
	discoveryMinBudget  = 30 * time.Second
	discoveryJobSlack   = 5 * time.Second
)

type discoveryJob struct {
	user     string
	slug     string
	pluginID string
	req      services.DiscoveryRequest
}

func (b *Broker) ensureDiscoveryWorkers() {
	b.discOnce.Do(func() {
		for i := 0; i < discoveryWorkers; i++ {
			go b.discoveryWorker()
		}
	})
}

func (b *Broker) discoveryWorker() {
	for {
		select {
		case <-b.discStop:
			return
		case job := <-b.discCh:
			b.runDiscovery(job)
		}
	}
}

// discoveryTimeout bounds one whole request: it has to outlast any rpc-list
// wait the configuration allows, otherwise the worker would cut the call short.
func (b *Broker) discoveryTimeout() time.Duration {
	longest := discoveryMinBudget
	if m := b.cfg.Platform.RPCMaxTimeout; m > longest {
		longest = m
	}
	if d := b.cfg.Platform.RPCDefaultTimeout; d > longest {
		longest = d
	}
	return longest + discoveryJobSlack
}

func (b *Broker) runDiscovery(job discoveryJob) {
	ctx, cancel := context.WithTimeout(b.discCtx, b.discoveryTimeout())
	defer cancel()
	accountID := b.plat.AccountIDForMQTTUser(job.user)
	rep := b.plat.HandleDiscovery(ctx, accountID, job.slug, job.pluginID, job.req)
	b.publishDiscoveryReply(job.slug, job.pluginID, rep)
}

func (b *Broker) publishDiscoveryReply(slug, pluginID string, rep *services.DiscoveryReply) {
	if rep == nil {
		return
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		b.log.Warn("discovery reply marshal failed", "id", rep.ID, "err", err)
		return
	}
	topic := protocol.RulesDiscoveryReplyFor(strings.TrimRight(b.cfg.Rules.Prefix, "/"), slug, pluginID)
	if b.discPublish != nil {
		_ = b.discPublish(topic, raw)
		return
	}
	if err := b.Publish(topic, 1, false, raw); err != nil {
		b.log.Warn("discovery reply publish failed", "topic", topic, "err", err)
	}
}

// handleDiscoveryCommand serves the commands/{slug}/_platform/{target}/{kind}
// subtree. target must be the plugin's own id or _self: the reply topic is
// derived from the authenticated username, never from the topic, so a foreign
// target can only be a client bug and is dropped.
func (b *Broker) handleDiscoveryCommand(slug, target, kind string, payload []byte, user string) {
	prefix := strings.TrimRight(b.cfg.Rules.Prefix, "/")
	refTopic := protocol.RulesCommandsRootForAccount(prefix, slug) + protocol.PseudoPlatform + "/" + target + "/" + kind
	pluginID, ok := extPluginID(user)
	if !ok {
		b.note("warn", "discovery", "", user, "", refTopic, "malformed plugin username", len(payload))
		return
	}
	if !b.cfg.Rules.Enabled {
		b.note("warn", "discovery", "", user, "", refTopic, "rules bus disabled, discovery dropped", len(payload))
		return
	}
	req, errRep := services.ParseDiscoveryRequest(payload)
	if req == nil && errRep == nil {
		b.note("warn", "discovery", "", user, "", refTopic, "invalid envelope", len(payload))
		return
	}
	if errRep != nil {
		b.submitDiscovery(slug, pluginID, user, refTopic, *req, errRep)
		return
	}
	if kind != protocol.CmdDiscovery {
		b.note("warn", "discovery", "", user, "", refTopic, "unknown platform command", len(payload))
		b.submitDiscovery(slug, pluginID, user, refTopic, *req,
			services.NewDiscoveryError(req.ID, req.Method, services.DiscErrBadRequest, "unknown platform command "+kind))
		return
	}
	if target != pluginID && target != protocol.PluginSelfSegment {
		b.note("warn", "discovery", "", user, "", refTopic, "target "+target+" is not this plugin", len(payload))
		return
	}
	if !b.discLimiter.allow(user) {
		b.submitDiscovery(slug, pluginID, user, refTopic, *req,
			services.NewDiscoveryError(req.ID, req.Method, services.DiscErrRateLimited, "discovery rate limit exceeded"))
		return
	}
	b.ensureDiscoveryWorkers()
	select {
	case b.discCh <- discoveryJob{user: user, slug: slug, pluginID: pluginID, req: *req}:
	default:
		b.submitDiscovery(slug, pluginID, user, refTopic, *req,
			services.NewDiscoveryError(req.ID, req.Method, services.DiscErrOverloaded, "discovery queue is full, retry later"))
	}
}

// submitDiscovery publishes an error reply that never reaches the workers.
func (b *Broker) submitDiscovery(slug, pluginID, user, refTopic string, req services.DiscoveryRequest, rep *services.DiscoveryReply) {
	if rep == nil {
		return
	}
	b.publishDiscoveryReply(slug, pluginID, rep)
	detail := rep.Method
	if rep.Error != nil {
		detail += " " + rep.Error.Code
	}
	b.note("info", "discovery", "", user, "", protocol.RulesDiscoveryReplyFor(strings.TrimRight(b.cfg.Rules.Prefix, "/"), slug, pluginID), detail, 0)
}

// pluginRateLimiter is a per-plugin token bucket. It lives here instead of
// reusing the API limiter: that one is private to package api and counts
// HTTP requests, while discovery answers MQTT publishes from the broker.
type pluginRateLimiter struct {
	mu      sync.Mutex
	perSec  float64
	burst   float64
	now     func() time.Time
	buckets map[string]*discoveryBucket
}

type discoveryBucket struct {
	tokens float64
	last   time.Time
}

func newPluginRateLimiter(perSec float64, burst int) *pluginRateLimiter {
	return &pluginRateLimiter{
		perSec:  perSec,
		burst:   float64(burst),
		now:     time.Now,
		buckets: map[string]*discoveryBucket{},
	}
}

func (l *pluginRateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	bk := l.buckets[key]
	if bk == nil {
		if len(l.buckets) >= 1024 {
			for k, v := range l.buckets {
				if now.Sub(v.last) > 2*time.Minute {
					delete(l.buckets, k)
				}
			}
		}
		bk = &discoveryBucket{tokens: l.burst, last: now}
		l.buckets[key] = bk
	}
	if elapsed := now.Sub(bk.last).Seconds(); elapsed > 0 {
		bk.tokens = math.Min(l.burst, bk.tokens+elapsed*l.perSec)
	}
	bk.last = now
	if bk.tokens < 1 {
		return false
	}
	bk.tokens--
	return true
}
