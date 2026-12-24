package twitch

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	eventSubURL                 = "wss://eventsub.wss.twitch.tv/ws?keepalive_timeout_seconds=30"
	eventSubConnA               = "twitch-eventsub-a"
	eventSubConnB               = "twitch-eventsub-b"
	timerEventSubReconnect      = "twitch-eventsub-reconnect"
	timerEventSubWatchdog       = "twitch-eventsub-watchdog"
	defaultEventSubKeepaliveSec = 30
	eventSubWatchdogGraceSec    = 15
	eventSubSubBudgetSec        = 12
	eventSubMaxBackoffSec       = 60
	eventSubInitBackoffSec      = 5
)

type eventSubEnvelope struct {
	Metadata struct {
		MessageType      string `json:"message_type"`
		SubscriptionType string `json:"subscription_type"`
	} `json:"metadata"`
	Payload struct {
		Session *struct {
			ID                      string `json:"id"`
			KeepaliveTimeoutSeconds int    `json:"keepalive_timeout_seconds"`
			ReconnectURL            string `json:"reconnect_url"`
		} `json:"session"`
		Subscription *struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"subscription"`
		Event json.RawMessage `json:"event"`
	} `json:"payload"`
}

func (p *Plugin) startEventSub() {
	if !p.client.Auth().IsSignedIn() {
		return
	}
	_ = p.host.SetTimer(timerEventSubReconnect, "", 0)

	if p.esActiveConnID == "" {
		p.esActiveConnID = eventSubConnA
	}
	p.esConnected = false
	p.esSessionID = ""
	if err := p.host.WSConnect(WSConnectRequest{
		ConnID:    p.esActiveConnID,
		URL:       eventSubURL,
		TimeoutMs: 10000,
	}); err != nil {
		p.host.Log("EventSub connect failed: " + err.Error())
		p.scheduleEventSubReconnect()
	}
}

func (p *Plugin) stopEventSub() {
	if p.esActiveConnID != "" {
		_ = p.host.WSClose(p.esActiveConnID)
	}
	if p.esPendingConnID != "" {
		_ = p.host.WSClose(p.esPendingConnID)
	}
	p.esActiveConnID = ""
	p.esPendingConnID = ""
	p.esConnected = false
	p.esSessionID = ""
	p.esBackoffSec = 0
	p.esLastMsgAt = 0
	p.esKeepaliveSec = defaultEventSubKeepaliveSec
	_ = p.host.SetTimer(timerEventSubReconnect, "", 0)
	_ = p.host.SetTimer(timerEventSubWatchdog, "", 0)
}

func (p *Plugin) scheduleEventSubReconnect() {
	if !p.client.Auth().IsSignedIn() {
		return
	}
	if p.esBackoffSec <= 0 {
		p.esBackoffSec = eventSubInitBackoffSec
	} else {
		p.esBackoffSec = min(p.esBackoffSec*2, eventSubMaxBackoffSec)
	}
	p.host.Log(fmt.Sprintf("Scheduling EventSub reconnect in %ds", p.esBackoffSec))
	_ = p.host.SetTimer(timerEventSubReconnect, "", uint32(p.esBackoffSec)*1000)
}

func (p *Plugin) armEventSubWatchdog() {
	if p.esKeepaliveSec <= 0 {
		p.esKeepaliveSec = defaultEventSubKeepaliveSec
	}
	intervalMs := uint32(p.esKeepaliveSec) * 1000
	_ = p.host.SetTimer(timerEventSubWatchdog, "", intervalMs)
}

func (p *Plugin) checkEventSubWatchdog() {
	if !p.esConnected || p.esActiveConnID == "" {
		_ = p.host.SetTimer(timerEventSubWatchdog, "", 0)
		return
	}
	keepalive := p.esKeepaliveSec
	if keepalive <= 0 {
		keepalive = defaultEventSubKeepaliveSec
	}
	if p.host.Now().Unix()-p.esLastMsgAt > int64(keepalive+eventSubWatchdogGraceSec) {
		p.host.Log("EventSub keepalive watchdog expired; reconnecting")
		oldConn := p.esActiveConnID
		p.esConnected = false
		p.esSessionID = ""
		_ = p.host.SetTimer(timerEventSubWatchdog, "", 0)
		if oldConn != "" {
			_ = p.host.WSClose(oldConn)
		}
		p.esActiveConnID = alternateEventSubConn(oldConn)
		p.startEventSub()
	}
}

func alternateEventSubConn(current string) string {
	if current == eventSubConnA {
		return eventSubConnB
	}
	return eventSubConnA
}

// OnWSEvent handles asynchronous WebSocket events delivered by PoundControl's pc_on_ws_event export.
func (p *Plugin) OnWSEvent(ev WSEvent) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ensureAuthLoaded()

	if ev.ConnID != p.esActiveConnID && ev.ConnID != p.esPendingConnID {
		return nil
	}

	switch ev.Event {
	case "open":
		p.esLastMsgAt = p.host.Now().Unix()

	case "message":
		p.esLastMsgAt = p.host.Now().Unix()
		p.handleEventSubMessage(ev.ConnID, ev.Data)

	case "error", "closed":
		if ev.Error != "" {
			p.host.Log(fmt.Sprintf("EventSub %s (%s): %s", ev.Event, ev.ConnID, ev.Error))
		}
		if ev.ConnID == p.esPendingConnID {
			p.esPendingConnID = ""
			if p.esActiveConnID == "" {
				p.scheduleEventSubReconnect()
			}
			return nil
		}
		p.esConnected = false
		p.esSessionID = ""
		_ = p.host.SetTimer(timerEventSubWatchdog, "", 0)
		if p.client.Auth().IsSignedIn() && p.esPendingConnID == "" {
			p.scheduleEventSubReconnect()
		}
	}
	return nil
}

func (p *Plugin) handleEventSubMessage(connID, data string) {
	var env eventSubEnvelope
	if err := json.Unmarshal([]byte(data), &env); err != nil {
		p.host.Log("EventSub decode error: " + err.Error())
		return
	}

	switch env.Metadata.MessageType {
	case "session_welcome":
		if env.Payload.Session == nil || env.Payload.Session.ID == "" {
			return
		}
		sess := env.Payload.Session
		keepalive := sess.KeepaliveTimeoutSeconds
		if keepalive <= 0 {
			keepalive = defaultEventSubKeepaliveSec
		}

		// Zero-downtime reconnect handoff: Twitch migrates existing subscriptions to the new session.
		if connID == p.esPendingConnID {
			oldConn := p.esActiveConnID
			p.esActiveConnID = connID
			p.esPendingConnID = ""
			p.esSessionID = sess.ID
			p.esKeepaliveSec = keepalive
			p.esConnected = true
			p.esBackoffSec = 0
			p.armEventSubWatchdog()
			if oldConn != "" && oldConn != connID {
				_ = p.host.WSClose(oldConn)
			}
			p.host.Log("EventSub reconnect handoff complete")
			return
		}

		p.esSessionID = sess.ID
		p.esKeepaliveSec = keepalive
		p.esConnected = true
		p.esBackoffSec = 0
		p.armEventSubWatchdog()
		p.host.Log("EventSub connected; subscribing to channel events")
		p.subscribeEventSub(sess.ID)

	case "session_keepalive":
		// esLastMsgAt already updated.

	case "session_reconnect":
		if env.Payload.Session == nil {
			return
		}
		nextURL := strings.TrimSpace(env.Payload.Session.ReconnectURL)
		if !strings.HasPrefix(nextURL, "wss://") {
			p.host.Log("EventSub ignored invalid reconnect URL")
			return
		}
		pendingID := alternateEventSubConn(p.esActiveConnID)
		p.esPendingConnID = pendingID
		if err := p.host.WSConnect(WSConnectRequest{
			ConnID:    pendingID,
			URL:       nextURL,
			TimeoutMs: 10000,
		}); err != nil {
			p.esPendingConnID = ""
			p.host.Log("EventSub reconnect dial failed: " + err.Error())
		}

	case "revocation":
		if env.Payload.Subscription != nil {
			p.host.Log(fmt.Sprintf("EventSub subscription revoked: %s (%s)", env.Payload.Subscription.Type, env.Payload.Subscription.Status))
		}

	case "notification":
		p.handleEventSubNotification(env.Metadata.SubscriptionType, env.Payload.Event)
	}
}

func (p *Plugin) subscribeEventSub(sessionID string) {
	bid := strings.TrimSpace(p.client.Auth().UserID)
	if bid == "" {
		u, err := p.client.GetCurrentUser()
		if err != nil {
			p.host.Log("EventSub skipped subscriptions: " + err.Error())
			return
		}
		bid = u.ID
	}

	type subSpec struct {
		subType   string
		version   string
		condition map[string]string
	}
	subs := []subSpec{
		{
			subType:   "channel.shield_mode.begin",
			version:   "1",
			condition: map[string]string{"broadcaster_user_id": bid, "moderator_user_id": bid},
		},
		{
			subType:   "channel.shield_mode.end",
			version:   "1",
			condition: map[string]string{"broadcaster_user_id": bid, "moderator_user_id": bid},
		},
		{
			subType:   "stream.online",
			version:   "1",
			condition: map[string]string{"broadcaster_user_id": bid},
		},
		{
			subType:   "stream.offline",
			version:   "1",
			condition: map[string]string{"broadcaster_user_id": bid},
		},
		{
			subType:   "channel.update",
			version:   "2",
			condition: map[string]string{"broadcaster_user_id": bid},
		},
	}
	if !p.isScopeMissing("channel:manage:redemptions") {
		subs = append(subs,
			subSpec{
				subType:   "channel.channel_points_custom_reward.add",
				version:   "1",
				condition: map[string]string{"broadcaster_user_id": bid},
			},
			subSpec{
				subType:   "channel.channel_points_custom_reward.update",
				version:   "1",
				condition: map[string]string{"broadcaster_user_id": bid},
			},
			subSpec{
				subType:   "channel.channel_points_custom_reward.remove",
				version:   "1",
				condition: map[string]string{"broadcaster_user_id": bid},
			},
		)
	}

	start := p.host.Now().Unix()
	for _, s := range subs {
		if p.host.Now().Unix()-start >= eventSubSubBudgetSec {
			p.host.Log("EventSub subscription time budget reached; stopping remaining subscriptions")
			break
		}
		if err := p.client.CreateEventSubSubscription(s.subType, s.version, s.condition, sessionID); err != nil {
			p.host.Log(fmt.Sprintf("EventSub subscribe %s failed: %v", s.subType, err))
		}
	}
}

func (p *Plugin) handleEventSubNotification(subType string, raw json.RawMessage) {
	switch subType {
	case "channel.shield_mode.begin", "channel.shield_mode.end":
		var ev struct {
			BroadcasterUserID string `json:"broadcaster_user_id"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil || ev.BroadcasterUserID == "" {
			return
		}
		active := subType == "channel.shield_mode.begin"
		p.shieldCache[ev.BroadcasterUserID] = active
		p.renderShieldSlotsForChannel(ev.BroadcasterUserID, active, "")

	case "stream.online":
		var ev struct {
			BroadcasterUserID string `json:"broadcaster_user_id"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil || ev.BroadcasterUserID == "" {
			return
		}
		info := p.streamCache[ev.BroadcasterUserID]
		info.Live = true
		p.streamCache[ev.BroadcasterUserID] = info
		if p.hasViewerSlotForBroadcaster(ev.BroadcasterUserID) {
			if fetched, err := p.client.GetStream(ev.BroadcasterUserID); err == nil {
				p.streamCache[ev.BroadcasterUserID] = fetched
				info = fetched
			}
		}
		for _, slot := range p.slots {
			if slot.actionUUID == ActionViewerCount && p.slotMatchesBroadcaster(slot, ev.BroadcasterUserID) {
				p.renderViewerSlot(slot, info, "")
			}
		}

	case "stream.offline":
		var ev struct {
			BroadcasterUserID string `json:"broadcaster_user_id"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil || ev.BroadcasterUserID == "" {
			return
		}
		info := StreamInfo{Live: false}
		p.streamCache[ev.BroadcasterUserID] = info
		for _, slot := range p.slots {
			if slot.actionUUID == ActionViewerCount && p.slotMatchesBroadcaster(slot, ev.BroadcasterUserID) {
				p.renderViewerSlot(slot, info, "")
			}
		}

	case "channel.update":
		var ev struct {
			BroadcasterUserID string `json:"broadcaster_user_id"`
			Title             string `json:"title"`
			CategoryName      string `json:"category_name"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil || ev.BroadcasterUserID == "" {
			return
		}
		if info, ok := p.streamCache[ev.BroadcasterUserID]; ok {
			if ev.Title != "" {
				info.Title = ev.Title
			}
			if ev.CategoryName != "" {
				info.GameName = ev.CategoryName
			}
			p.streamCache[ev.BroadcasterUserID] = info
		}

	case "channel.channel_points_custom_reward.add", "channel.channel_points_custom_reward.update":
		var r CustomReward
		if err := json.Unmarshal(raw, &r); err != nil || r.ID == "" {
			return
		}
		p.rewardCache[r.ID] = r
		p.rewardsLoaded = true
		p.publishRewardOptions()
		p.renderRewardSlotsForID(r.ID, "")

	case "channel.channel_points_custom_reward.remove":
		var r struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &r); err != nil || r.ID == "" {
			return
		}
		delete(p.rewardCache, r.ID)
		p.publishRewardOptions()
		p.renderRewardSlotsForID(r.ID, "")
	}
}

func (p *Plugin) hasViewerSlotForBroadcaster(broadcasterID string) bool {
	for _, slot := range p.slots {
		if slot.actionUUID == ActionViewerCount && p.slotMatchesBroadcaster(slot, broadcasterID) {
			return true
		}
	}
	return false
}
