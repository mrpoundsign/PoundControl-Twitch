package twitch

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fakeHost struct {
	now            time.Time
	globalSettings map[string]any
	visuals        map[string][]VisualPatch
	timers         map[string]uint32
	logs           []string
	requests       []HTTPRequest
	wsConnects     []WSConnectRequest
	wsSent         []string
	wsClosed       []string
	dynamicOptions map[string][]SelectOption
	handler        func(req HTTPRequest) HTTPResponse
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		now:            time.Unix(1_700_000_000, 0),
		globalSettings: make(map[string]any),
		visuals:        make(map[string][]VisualPatch),
		timers:         make(map[string]uint32),
		dynamicOptions: make(map[string][]SelectOption),
	}
}

func (f *fakeHost) UpdateVisual(ctxID string, patch VisualPatch) {
	f.visuals[ctxID] = append(f.visuals[ctxID], patch)
}

func (f *fakeHost) SaveSettings(_ string, _ map[string]any) error {
	return nil
}

func (f *fakeHost) GetGlobalSettings() map[string]any {
	raw, _ := json.Marshal(f.globalSettings)
	var cp map[string]any
	_ = json.Unmarshal(raw, &cp)
	if cp == nil {
		cp = make(map[string]any)
	}
	return cp
}

func (f *fakeHost) SaveGlobalSettings(settings map[string]any) error {
	raw, _ := json.Marshal(settings)
	var cp map[string]any
	_ = json.Unmarshal(raw, &cp)
	f.globalSettings = cp
	return nil
}

func (f *fakeHost) Log(msg string) {
	f.logs = append(f.logs, msg)
}

func (f *fakeHost) HTTPRequest(req HTTPRequest) HTTPResponse {
	f.requests = append(f.requests, req)
	if f.handler != nil {
		return f.handler(req)
	}
	return HTTPResponse{Status: 500, Body: `{"message":"unhandled mock request"}`}
}

func (f *fakeHost) SetTimer(timerID, _ string, intervalMs uint32) error {
	if intervalMs == 0 {
		delete(f.timers, timerID)
	} else {
		f.timers[timerID] = intervalMs
	}
	return nil
}

func (f *fakeHost) WSConnect(req WSConnectRequest) error {
	f.wsConnects = append(f.wsConnects, req)
	return nil
}

func (f *fakeHost) WSSend(connID, msg string) error {
	f.wsSent = append(f.wsSent, connID+":"+msg)
	return nil
}

func (f *fakeHost) WSClose(connID string) error {
	f.wsClosed = append(f.wsClosed, connID)
	return nil
}

func (f *fakeHost) SetDynamicOptions(key string, opts []SelectOption) error {
	cp := make([]SelectOption, len(opts))
	copy(cp, opts)
	f.dynamicOptions[key] = cp
	return nil
}

func (f *fakeHost) Now() time.Time {
	return f.now
}

func (f *fakeHost) lastVisual(t *testing.T, ctxID string) VisualPatch {
	t.Helper()
	list := f.visuals[ctxID]
	if len(list) == 0 {
		t.Fatalf("expected visual update for %q, got none", ctxID)
	}
	return list[len(list)-1]
}

func seedSignedInHost(host *fakeHost) {
	host.globalSettings = map[string]any{
		SettingClientID:     "test-client-id",
		SettingAccessToken:  "tok-valid",
		SettingRefreshToken: "ref-valid",
		SettingExpiresAt:    float64(host.now.Unix() + 3600),
		SettingUserID:       "1001",
		SettingUserLogin:    "streamer",
		SettingDisplayName:  "Streamer",
		SettingScopes:       strings.Fields(requiredScopes),
	}
}

func validateAllScopesResponse() HTTPResponse {
	b, _ := json.Marshal(ValidateResponse{
		ClientID:  "test-client-id",
		Login:     "streamer",
		UserID:    "1001",
		ExpiresIn: 3600,
		Scopes:    strings.Fields(requiredScopes),
	})
	return HTTPResponse{Status: 200, Body: string(b)}
}

func TestBuildManifest(t *testing.T) {
	m := BuildManifest()
	if m.UUID != PluginUUID {
		t.Fatalf("unexpected manifest UUID: %q", m.UUID)
	}
	if len(m.Permissions.AllowedHosts) != 3 {
		t.Fatalf("expected 3 allowed hosts, got %v", m.Permissions.AllowedHosts)
	}
	wantHosts := []string{"id.twitch.tv", "api.twitch.tv", "eventsub.wss.twitch.tv"}
	for i, h := range wantHosts {
		if m.Permissions.AllowedHosts[i] != h {
			t.Fatalf("allowedHosts[%d] = %q, want %q", i, m.Permissions.AllowedHosts[i], h)
		}
	}
	assertValidSVGDataURI(t, "manifest.icon", m.Icon)
	assertValidSVGDataURI(t, "manifest.categoryIcon", m.CategoryIcon)

	wantGlobalTypes := map[string]string{
		SettingAuthStatus:   "info",
		SettingDeviceCode:   "info",
		SettingVerifyURL:    "link",
		SettingAuthConnect:  "button",
		SettingAuthSignOut:  "button",
		SettingClientID:     "password",
		SettingAccessToken:  "password",
		SettingRefreshToken: "password",
	}
	if len(m.GlobalSettingsSchema) != len(wantGlobalTypes) {
		t.Fatalf("expected %d globalSettingsSchema fields, got %d", len(wantGlobalTypes), len(m.GlobalSettingsSchema))
	}
	for _, f := range m.GlobalSettingsSchema {
		wantType, ok := wantGlobalTypes[f.Key]
		if !ok {
			t.Fatalf("unexpected globalSettingsSchema field %q", f.Key)
		}
		if f.Type != wantType {
			t.Fatalf("global field %q type = %q, want %q", f.Key, f.Type, wantType)
		}
		if f.Key == SettingClientID && f.Default != nil {
			t.Fatalf("expected %q Default to be nil so built-in Client ID stays hidden, got %v", SettingClientID, f.Default)
		}
		delete(wantGlobalTypes, f.Key)
	}
	if len(wantGlobalTypes) != 0 {
		t.Fatalf("missing globalSettingsSchema fields: %v", wantGlobalTypes)
	}

	if len(m.Actions) != 13 {
		t.Fatalf("expected 13 actions, got %d", len(m.Actions))
	}
	var sawRewardAction bool
	seen := make(map[string]struct{}, len(m.Actions))
	for _, a := range m.Actions {
		if a.UUID == "" || a.Name == "" {
			t.Fatalf("invalid action descriptor: %+v", a)
		}
		if a.UUID == PluginUUID+".auth" {
			t.Fatalf("unexpected legacy auth action in manifest")
		}
		if _, dup := seen[a.UUID]; dup {
			t.Fatalf("duplicate action UUID: %q", a.UUID)
		}
		seen[a.UUID] = struct{}{}
		assertValidSVGDataURI(t, a.UUID, a.DefaultImage)
		if a.UUID == ActionChannelReward {
			sawRewardAction = true
			if len(a.SettingsSchema) == 0 || a.SettingsSchema[0].OptionsKey != OptionsKeyRewards {
				t.Fatalf("expected ActionChannelReward rewardId field to use optionsKey %q, got %+v", OptionsKeyRewards, a.SettingsSchema)
			}
		}
	}
	if !sawRewardAction {
		t.Fatalf("expected ActionChannelReward in manifest actions")
	}
}

func assertValidSVGDataURI(t *testing.T, label, uri string) {
	t.Helper()
	const prefix = "data:image/svg+xml;base64,"
	if !strings.HasPrefix(uri, prefix) {
		t.Fatalf("%s: expected base64 SVG data URI, got %q", label, uri)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, prefix))
	if err != nil {
		t.Fatalf("%s: invalid base64 SVG: %v", label, err)
	}
	svg := string(raw)
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "</svg>") {
		t.Fatalf("%s: decoded payload is not an SVG: %s", label, svg)
	}
}

func assertButtonState(t *testing.T, gs map[string]any, key, wantLabel string, wantDisabled bool) {
	t.Helper()
	raw, ok := gs[key].(map[string]any)
	if !ok {
		t.Fatalf("expected %s to be map, got %T (%v)", key, gs[key], gs[key])
	}
	if got, _ := raw["label"].(string); got != wantLabel {
		t.Fatalf("%s label = %q, want %q", key, got, wantLabel)
	}
	if got, _ := raw["disabled"].(bool); got != wantDisabled {
		t.Fatalf("%s disabled = %v, want %v", key, got, wantDisabled)
	}
}

func TestDeviceAuthFullFlowAndSignOut(t *testing.T) {
	origClientID := DefaultClientID
	DefaultClientID = ""
	t.Cleanup(func() { DefaultClientID = origClientID })

	host := newFakeHost()
	pollStep := 0
	userCalls := 0
	revoked := false

	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "POST" && req.URL == twitchAuthBase+"/oauth2/device":
			vals, _ := url.ParseQuery(req.Body)
			if vals.Get("client_id") != "cid-123" {
				return HTTPResponse{Status: 400, Body: `{"message":"bad client_id"}`}
			}
			if !strings.Contains(vals.Get("scopes"), "moderator:manage:shield_mode") {
				return HTTPResponse{Status: 400, Body: `{"message":"missing scopes"}`}
			}
			return HTTPResponse{
				Status: 200,
				Body:   `{"device_code":"dev-xyz","expires_in":1800,"interval":5,"user_code":"ABCD-1234","verification_uri":"https://www.twitch.tv/activate?device-code=ABCD-1234"}`,
			}
		case req.Method == "POST" && req.URL == twitchAuthBase+"/oauth2/token":
			pollStep++
			switch pollStep {
			case 1:
				return HTTPResponse{Status: 400, Body: `{"status":400,"message":"authorization_pending"}`}
			case 2:
				return HTTPResponse{Status: 400, Body: `{"status":400,"message":"slow_down"}`}
			default:
				return HTTPResponse{
					Status: 200,
					Body:   `{"access_token":"tok-fresh","refresh_token":"ref-fresh","expires_in":14400,"token_type":"bearer"}`,
				}
			}
		case req.Method == "GET" && req.URL == twitchHelixBase+"/helix/users":
			userCalls++
			return HTTPResponse{
				Status: 200,
				Body:   `{"data":[{"id":"42","login":"mrpoundsign","display_name":"MrPoundSign"}]}`,
			}
		case req.Method == "POST" && req.URL == twitchAuthBase+"/oauth2/revoke":
			revoked = true
			return HTTPResponse{Status: 200}
		default:
			return HTTPResponse{Status: 404, Body: `{"message":"unexpected"}`}
		}
	}

	p := NewPlugin(host)

	// Missing Client ID -> error + helpful status message.
	err := p.HandleConfigAction(ConfigActionEvent{Action: SettingAuthConnect})
	if !errors.Is(err, ErrMissingClientID) {
		t.Fatalf("expected ErrMissingClientID, got %v", err)
	}
	if got := host.globalSettings[SettingAuthStatus]; got != "Configure a Twitch Client ID under Advanced first." {
		t.Fatalf("unexpected missing client ID status: %v", got)
	}

	// Connect with transient Client ID -> starts Device Auth.
	if err := p.HandleConfigAction(ConfigActionEvent{
		Action:   SettingAuthConnect,
		Settings: map[string]any{SettingClientID: "cid-123"},
	}); err != nil {
		t.Fatalf("HandleConfigAction(connect) error = %v", err)
	}
	if host.timers[timerAuth] != 5000 {
		t.Fatalf("expected auth timer 5000ms, got %d", host.timers[timerAuth])
	}
	if host.globalSettings[SettingAuthStatus] != "Waiting for Twitch authorization..." {
		t.Fatalf("unexpected pending status: %v", host.globalSettings[SettingAuthStatus])
	}
	dcMap, ok := host.globalSettings[SettingDeviceCode].(map[string]any)
	if !ok || dcMap["text"] != "ABCD-1234" || dcMap["copyable"] != true {
		t.Fatalf("unexpected deviceCode payload: %#v", host.globalSettings[SettingDeviceCode])
	}
	if host.globalSettings[SettingVerifyURL] != "https://www.twitch.tv/activate?device-code=ABCD-1234" {
		t.Fatalf("unexpected verificationUrl: %v", host.globalSettings[SettingVerifyURL])
	}
	assertButtonState(t, host.globalSettings, SettingAuthConnect, "Cancel Sign-In", false)
	assertButtonState(t, host.globalSettings, SettingAuthSignOut, "Sign Out", true)

	// Poll 1: pending.
	_ = p.OnTimer(TimerEvent{TimerID: timerAuth})
	if host.timers[timerAuth] != 5000 {
		t.Fatalf("expected timer to stay 5000ms on pending, got %d", host.timers[timerAuth])
	}

	// Poll 2: slow_down -> increases interval to 10000ms.
	_ = p.OnTimer(TimerEvent{TimerID: timerAuth})
	if host.timers[timerAuth] != 10000 {
		t.Fatalf("expected timer backoff to 10000ms, got %d", host.timers[timerAuth])
	}

	// Poll 3: authorized!
	_ = p.OnTimer(TimerEvent{TimerID: timerAuth})
	if _, stillArmed := host.timers[timerAuth]; stillArmed {
		t.Fatalf("expected auth timer to be cleared after success")
	}
	if host.globalSettings[SettingAccessToken] != "tok-fresh" || host.globalSettings[SettingRefreshToken] != "ref-fresh" {
		t.Fatalf("expected fresh tokens persisted, got %#v", host.globalSettings)
	}
	if host.globalSettings[SettingUserID] != "42" || host.globalSettings[SettingUserLogin] != "mrpoundsign" {
		t.Fatalf("expected user info persisted, got %#v", host.globalSettings)
	}
	if host.globalSettings[SettingDeviceCode] != "" || host.globalSettings[SettingVerifyURL] != "" {
		t.Fatalf("expected pending deviceCode/verificationUrl cleared, got %#v", host.globalSettings)
	}
	if host.globalSettings[SettingAuthStatus] != "Connected as MrPoundSign (@mrpoundsign)" {
		t.Fatalf("unexpected connected status: %v", host.globalSettings[SettingAuthStatus])
	}
	assertButtonState(t, host.globalSettings, SettingAuthConnect, "Verify Connection", false)
	assertButtonState(t, host.globalSettings, SettingAuthSignOut, "Sign Out", false)

	// Clicking authConnect while signed in verifies connection.
	if err := p.HandleConfigAction(ConfigActionEvent{Action: SettingAuthConnect}); err != nil {
		t.Fatalf("verify connection error = %v", err)
	}
	if userCalls != 2 {
		t.Fatalf("expected 2 /helix/users calls (initial + verify), got %d", userCalls)
	}

	// Clicking authSignOut revokes token, clears OS keyring secrets (""), and preserves ClientID.
	if err := p.HandleConfigAction(ConfigActionEvent{Action: SettingAuthSignOut}); err != nil {
		t.Fatalf("sign out error = %v", err)
	}
	if !revoked {
		t.Fatalf("expected token revocation call on signout")
	}
	if p.client.Auth().IsSignedIn() {
		t.Fatalf("expected signed out state")
	}
	if p.client.EffectiveClientID() != "cid-123" || host.globalSettings[SettingClientID] != "cid-123" {
		t.Fatalf("expected ClientID preserved after signout, got client=%q gs=%v", p.client.EffectiveClientID(), host.globalSettings[SettingClientID])
	}
	if tok, has := host.globalSettings[SettingAccessToken]; !has || tok != "" {
		t.Fatalf("expected explicit empty accessToken to clear OS keyring, got (%v, %v)", tok, has)
	}
	if ref, has := host.globalSettings[SettingRefreshToken]; !has || ref != "" {
		t.Fatalf("expected explicit empty refreshToken to clear OS keyring, got (%v, %v)", ref, has)
	}
	if host.globalSettings[SettingUserID] != "" || host.globalSettings[SettingUserLogin] != "" {
		t.Fatalf("expected user info cleared on signout, got %#v", host.globalSettings)
	}
	if host.globalSettings[SettingAuthStatus] != "Signed out" {
		t.Fatalf("unexpected signout status: %v", host.globalSettings[SettingAuthStatus])
	}
	assertButtonState(t, host.globalSettings, SettingAuthConnect, "Sign In with Twitch", false)
	assertButtonState(t, host.globalSettings, SettingAuthSignOut, "Sign Out", true)
}

func TestDeviceAuthCancel(t *testing.T) {
	host := newFakeHost()
	host.handler = func(req HTTPRequest) HTTPResponse {
		if req.Method == "POST" && req.URL == twitchAuthBase+"/oauth2/device" {
			return HTTPResponse{
				Status: 200,
				Body:   `{"device_code":"dev-cancel","expires_in":1800,"interval":5,"user_code":"CANC-5678","verification_uri":"https://www.twitch.tv/activate"}`,
			}
		}
		return HTTPResponse{Status: 404}
	}

	p := NewPlugin(host)
	if err := p.HandleConfigAction(ConfigActionEvent{
		Action:   SettingAuthConnect,
		Settings: map[string]any{SettingClientID: "cid-cancel"},
	}); err != nil {
		t.Fatalf("start device auth error = %v", err)
	}
	if host.timers[timerAuth] != 5000 {
		t.Fatalf("expected auth timer armed")
	}

	// Second click cancels pending Device Auth cleanly.
	if err := p.HandleConfigAction(ConfigActionEvent{Action: SettingAuthConnect}); err != nil {
		t.Fatalf("cancel device auth error = %v", err)
	}
	if _, stillArmed := host.timers[timerAuth]; stillArmed {
		t.Fatalf("expected auth timer stopped on cancel")
	}
	if host.globalSettings[SettingDeviceCode] != "" || host.globalSettings[SettingVerifyURL] != "" {
		t.Fatalf("expected deviceCode and verificationUrl cleared on cancel, got %#v", host.globalSettings)
	}
	if host.globalSettings[SettingAuthStatus] != "Sign-in canceled" {
		t.Fatalf("unexpected cancel status: %v", host.globalSettings[SettingAuthStatus])
	}
	assertButtonState(t, host.globalSettings, SettingAuthConnect, "Sign In with Twitch", false)
	assertButtonState(t, host.globalSettings, SettingAuthSignOut, "Sign Out", true)
}

func TestHandleGlobalSettingsAndLegacyMigration(t *testing.T) {
	t.Run("legacy_migration", func(t *testing.T) {
		host := newFakeHost()
		host.globalSettings = map[string]any{
			legacyAuthKey: map[string]any{
				"clientId":     "legacy-cid",
				"accessToken":  "legacy-tok",
				"refreshToken": "legacy-ref",
				"expiresAt":    float64(host.now.Unix() + 3600),
				"userId":       "777",
				"userLogin":    "legacyuser",
				"displayName":  "LegacyUser",
			},
		}
		p := NewPlugin(host)
		_ = p.HandleEvent(ActionEvent{
			Type:       "willAppear",
			Context:    "v-legacy",
			ActionUUID: ActionViewerCount,
		})
		if _, hasLegacy := host.globalSettings[legacyAuthKey]; hasLegacy {
			t.Fatalf("expected legacy auth key removed after migration")
		}
		if host.globalSettings[SettingAccessToken] != "legacy-tok" || host.globalSettings[SettingUserLogin] != "legacyuser" {
			t.Fatalf("expected migrated flat keys, got %#v", host.globalSettings)
		}
		if host.globalSettings[SettingAuthStatus] != "Connected as LegacyUser (@legacyuser)" {
			t.Fatalf("unexpected migrated authStatus: %v", host.globalSettings[SettingAuthStatus])
		}
	})

	t.Run("edit_client_id_preserves_session_and_reset_clears", func(t *testing.T) {
		host := newFakeHost()
		seedSignedInHost(host)
		host.handler = func(req HTTPRequest) HTTPResponse {
			if req.Method == "GET" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/streams") {
				return HTTPResponse{Status: 200, Body: `{"data":[]}`}
			}
			return HTTPResponse{Status: 404}
		}

		p := NewPlugin(host)
		_ = p.HandleEvent(ActionEvent{
			Type:       "willAppear",
			Context:    "v-1",
			ActionUUID: ActionViewerCount,
		})
		if host.timers[timerPoll] == 0 {
			t.Fatalf("expected poll timer armed while signed in")
		}

		// Save only changes clientId -> keeps active session & user identity intact.
		if err := p.HandleGlobalSettings(map[string]any{
			SettingClientID:     "updated-cid",
			SettingAccessToken:  "tok-valid",
			SettingRefreshToken: "ref-valid",
		}); err != nil {
			t.Fatalf("HandleGlobalSettings(clientId edit) error = %v", err)
		}
		if p.client.Auth().UserID != "1001" || p.client.Auth().AccessToken != "tok-valid" {
			t.Fatalf("expected session preserved, got %+v", p.client.Auth())
		}
		if host.globalSettings[SettingClientID] != "updated-cid" {
			t.Fatalf("expected updated clientId persisted, got %v", host.globalSettings[SettingClientID])
		}

		// Clearing accessToken (e.g. Reset Defaults) clears auth, stops poll timer, updates ViewerCount tile.
		if err := p.HandleGlobalSettings(map[string]any{
			SettingClientID:     "updated-cid",
			SettingAccessToken:  "",
			SettingRefreshToken: "",
		}); err != nil {
			t.Fatalf("HandleGlobalSettings(reset) error = %v", err)
		}
		if p.client.Auth().IsSignedIn() {
			t.Fatalf("expected signed out after clearing accessToken")
		}
		if _, armed := host.timers[timerPoll]; armed {
			t.Fatalf("expected poll timer stopped after clearing accessToken")
		}
		if v := host.lastVisual(t, "v-1"); v.Subtitle == nil || *v.Subtitle != "Sign In" {
			t.Fatalf("expected ViewerCount tile to revert to Sign In, got %+v", v)
		}
		if host.globalSettings[SettingAuthStatus] != "Not signed in" {
			t.Fatalf("unexpected reset authStatus: %v", host.globalSettings[SettingAuthStatus])
		}
	})
}

func TestAutoRefreshOn401(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)

	cleared := false
	refreshed := false
	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "DELETE" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/moderation/chat"):
			if req.Headers["Authorization"] == "Bearer tok-valid" {
				return HTTPResponse{Status: 401, Body: `{"status":401,"message":"Invalid OAuth token"}`}
			}
			if req.Headers["Authorization"] == "Bearer tok-refreshed" {
				cleared = true
				return HTTPResponse{Status: 204}
			}
			return HTTPResponse{Status: 401}
		case req.Method == "POST" && req.URL == twitchAuthBase+"/oauth2/token":
			refreshed = true
			return HTTPResponse{
				Status: 200,
				Body:   `{"access_token":"tok-refreshed","refresh_token":"ref-2","expires_in":14400}`,
			}
		default:
			return HTTPResponse{Status: 404}
		}
	}

	p := NewPlugin(host)
	_ = p.HandleEvent(ActionEvent{
		Type:       "keyDown",
		Context:    "clear-1",
		ActionUUID: ActionClearChat,
	})

	if !refreshed || !cleared {
		t.Fatalf("expected token refresh and retry to succeed (refreshed=%v cleared=%v)", refreshed, cleared)
	}
	v := host.lastVisual(t, "clear-1")
	if v.Flash != "ok" || v.Subtitle == nil || *v.Subtitle != "Cleared" {
		t.Fatalf("unexpected clear chat visual: %+v", v)
	}
}

func TestChannelInfoAndCategoryLookup(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)

	var patched ChannelInfoPatch
	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "GET" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/games?name="):
			return HTTPResponse{Status: 200, Body: `{"data":[]}`}
		case req.Method == "GET" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/search/categories?query="):
			return HTTPResponse{Status: 200, Body: `{"data":[{"id":"1469308723","name":"Software and Game Development"}]}`}
		case req.Method == "PATCH" && req.URL == twitchHelixBase+"/helix/channels?broadcaster_id=1001":
			_ = json.Unmarshal([]byte(req.Body), &patched)
			return HTTPResponse{Status: 204}
		default:
			return HTTPResponse{Status: 404}
		}
	}

	p := NewPlugin(host)
	_ = p.HandleEvent(ActionEvent{
		Type:       "keyDown",
		Context:    "info-1",
		ActionUUID: ActionChannelInfo,
		Settings: map[string]any{
			"title":    "Building PoundControl!",
			"category": "Software Dev",
			"language": "en",
			"tags":     "Go, OpenSource, StreamDeck",
		},
	})

	if patched.Title != "Building PoundControl!" || patched.GameID != "1469308723" || patched.BroadcasterLanguage != "en" {
		t.Fatalf("unexpected channel patch: %+v", patched)
	}
	if len(patched.Tags) != 3 {
		t.Fatalf("expected 3 tags, got %v", patched.Tags)
	}
	if v := host.lastVisual(t, "info-1"); v.Flash != "ok" {
		t.Fatalf("expected ok flash, got %+v", v)
	}
}

func TestChatModesAndShieldModeToggles(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)

	curChat := ChatSettings{EmoteMode: false, FollowerMode: false, SubscriberMode: false, SlowMode: false}
	curShield := false

	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "GET" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/chat/settings"):
			raw, _ := json.Marshal(map[string]any{"data": []ChatSettings{curChat}})
			return HTTPResponse{Status: 200, Body: string(raw)}
		case req.Method == "PATCH" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/chat/settings"):
			var patch ChatSettingsPatch
			_ = json.Unmarshal([]byte(req.Body), &patch)
			if patch.EmoteMode != nil {
				curChat.EmoteMode = *patch.EmoteMode
			}
			if patch.FollowerMode != nil {
				curChat.FollowerMode = *patch.FollowerMode
				curChat.FollowerModeDuration = patch.FollowerModeDuration
			}
			if patch.SubscriberMode != nil {
				curChat.SubscriberMode = *patch.SubscriberMode
			}
			if patch.SlowMode != nil {
				curChat.SlowMode = *patch.SlowMode
				curChat.SlowModeWaitTime = patch.SlowModeWaitTime
			}
			raw, _ := json.Marshal(map[string]any{"data": []ChatSettings{curChat}})
			return HTTPResponse{Status: 200, Body: string(raw)}
		case req.Method == "GET" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/moderation/shield_mode"):
			raw, _ := json.Marshal(map[string]any{"data": []map[string]bool{{"is_active": curShield}}})
			return HTTPResponse{Status: 200, Body: string(raw)}
		case req.Method == "PUT" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/moderation/shield_mode"):
			var body struct {
				IsActive bool `json:"is_active"`
			}
			_ = json.Unmarshal([]byte(req.Body), &body)
			curShield = body.IsActive
			raw, _ := json.Marshal(map[string]any{"data": []map[string]bool{{"is_active": curShield}}})
			return HTTPResponse{Status: 200, Body: string(raw)}
		default:
			return HTTPResponse{Status: 404}
		}
	}

	p := NewPlugin(host)
	for _, ev := range []ActionEvent{
		{Type: "willAppear", Context: "emote-1", ActionUUID: ActionEmoteChat},
		{Type: "willAppear", Context: "follow-1", ActionUUID: ActionFollowersChat, Settings: map[string]any{"durationMinutes": "30"}},
		{Type: "willAppear", Context: "sub-1", ActionUUID: ActionSubChat},
		{Type: "willAppear", Context: "slow-1", ActionUUID: ActionSlowChat, Settings: map[string]any{"waitSeconds": "15"}},
		{Type: "willAppear", Context: "shield-1", ActionUUID: ActionShieldMode},
	} {
		_ = p.HandleEvent(ev)
	}

	// Poll timer should be armed automatically.
	if host.timers[timerPoll] == 0 {
		t.Fatalf("expected poll timer to be armed when live status buttons appear")
	}

	// Toggle each mode ON.
	_ = p.HandleEvent(ActionEvent{Type: "keyDown", Context: "emote-1", ActionUUID: ActionEmoteChat})
	_ = p.HandleEvent(ActionEvent{Type: "keyDown", Context: "follow-1", ActionUUID: ActionFollowersChat, Settings: map[string]any{"durationMinutes": "30"}})
	_ = p.HandleEvent(ActionEvent{Type: "keyDown", Context: "sub-1", ActionUUID: ActionSubChat})
	_ = p.HandleEvent(ActionEvent{Type: "keyDown", Context: "slow-1", ActionUUID: ActionSlowChat, Settings: map[string]any{"waitSeconds": "15"}})
	_ = p.HandleEvent(ActionEvent{Type: "keyDown", Context: "shield-1", ActionUUID: ActionShieldMode})

	if !curChat.EmoteMode || !curChat.FollowerMode || !curChat.SubscriberMode || !curChat.SlowMode || !curShield {
		t.Fatalf("expected all modes active, got chat=%+v shield=%v", curChat, curShield)
	}
	if v := host.lastVisual(t, "follow-1"); v.Subtitle == nil || *v.Subtitle != "30m" || v.BackgroundColor == nil || *v.BackgroundColor != colorActiveBg {
		t.Fatalf("expected followers subtitle 30m with active background, got %+v", v)
	}
	if v := host.lastVisual(t, "slow-1"); v.Subtitle == nil || *v.Subtitle != "15s" || v.BackgroundColor == nil || *v.BackgroundColor != colorActiveBg {
		t.Fatalf("expected slow subtitle 15s with active background, got %+v", v)
	}
	if v := host.lastVisual(t, "shield-1"); v.Subtitle == nil || *v.Subtitle != "ACTIVE" || *v.Color != colorShieldOn || v.BackgroundColor == nil || *v.BackgroundColor != colorShieldBg {
		t.Fatalf("expected shield ACTIVE red visual with shield background, got %+v", v)
	}

	// Toggle shield and emote mode back OFF -> clears background override.
	_ = p.HandleEvent(ActionEvent{Type: "keyDown", Context: "emote-1", ActionUUID: ActionEmoteChat})
	_ = p.HandleEvent(ActionEvent{Type: "keyDown", Context: "shield-1", ActionUUID: ActionShieldMode})
	if v := host.lastVisual(t, "emote-1"); v.BackgroundColor == nil || *v.BackgroundColor != "" {
		t.Fatalf("expected inactive emote mode to clear BackgroundColor, got %+v", v)
	}
	if v := host.lastVisual(t, "shield-1"); v.BackgroundColor == nil || *v.BackgroundColor != "" {
		t.Fatalf("expected inactive shield mode to clear BackgroundColor, got %+v", v)
	}

	// Disappear all slots -> poll timer stops.
	for _, id := range []string{"emote-1", "follow-1", "sub-1", "slow-1", "shield-1"} {
		_ = p.HandleEvent(ActionEvent{Type: "willDisappear", Context: id})
	}
	if _, stillArmed := host.timers[timerPoll]; stillArmed {
		t.Fatalf("expected poll timer to stop after all live buttons disappear")
	}
}

func TestBroadcastActionsAdClipMarkerChatAndViewers(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)

	var chatMessages []string
	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "POST" && req.URL == twitchHelixBase+"/helix/channels/commercial":
			return HTTPResponse{Status: 200, Body: `{"data":[{"length":90,"message":"","retry_after":480}]}`}
		case req.Method == "POST" && strings.HasPrefix(req.URL, twitchHelixBase+"/helix/clips"):
			return HTTPResponse{Status: 202, Body: `{"data":[{"id":"EpicClip42","edit_url":"https://clips.twitch.tv/EpicClip42/edit"}]}`}
		case req.Method == "POST" && req.URL == twitchHelixBase+"/helix/chat/messages":
			var body struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal([]byte(req.Body), &body)
			chatMessages = append(chatMessages, body.Message)
			return HTTPResponse{Status: 200, Body: `{"data":[{"message_id":"m1","is_sent":true}]}`}
		case req.Method == "POST" && req.URL == twitchHelixBase+"/helix/streams/markers":
			return HTTPResponse{Status: 200, Body: `{"data":[{"id":"mk1","position_seconds":3725,"description":"Boss kill"}]}`}
		case req.Method == "GET" && req.URL == twitchHelixBase+"/helix/streams?user_id=1001":
			return HTTPResponse{Status: 200, Body: `{"data":[{"viewer_count":1250,"title":"Live!","game_name":"Just Chatting","type":"live"}]}`}
		default:
			return HTTPResponse{Status: 404}
		}
	}

	p := NewPlugin(host)

	// Play Ad.
	_ = p.HandleEvent(ActionEvent{
		Type:       "keyDown",
		Context:    "ad-1",
		ActionUUID: ActionPlayAd,
		Settings:   map[string]any{"length": "90"},
	})
	if v := host.lastVisual(t, "ad-1"); v.Subtitle == nil || *v.Subtitle != "90s Ad Live" {
		t.Fatalf("unexpected ad visual: %+v", v)
	}

	// Create Clip with postToChat enabled.
	_ = p.HandleEvent(ActionEvent{
		Type:       "keyDown",
		Context:    "clip-1",
		ActionUUID: ActionCreateClip,
		Settings:   map[string]any{"postToChat": true},
	})
	if len(chatMessages) != 1 || !strings.Contains(chatMessages[0], "https://clips.twitch.tv/EpicClip42") {
		t.Fatalf("expected clip URL posted to chat, got %v", chatMessages)
	}

	// Direct Chat Message.
	_ = p.HandleEvent(ActionEvent{
		Type:       "keyDown",
		Context:    "chat-1",
		ActionUUID: ActionChatMessage,
		Settings:   map[string]any{"message": "Hello chat!"},
	})
	if len(chatMessages) != 2 || chatMessages[1] != "Hello chat!" {
		t.Fatalf("expected chat message sent, got %v", chatMessages)
	}

	// Stream Marker.
	_ = p.HandleEvent(ActionEvent{
		Type:       "keyDown",
		Context:    "marker-1",
		ActionUUID: ActionStreamMarker,
		Settings:   map[string]any{"description": "Boss kill"},
	})
	if v := host.lastVisual(t, "marker-1"); v.Subtitle == nil || *v.Subtitle != "1:02:05" {
		t.Fatalf("expected marker timestamp 1:02:05, got %+v", v)
	}

	// Viewer Count via poll timer.
	_ = p.HandleEvent(ActionEvent{
		Type:       "willAppear",
		Context:    "viewers-1",
		ActionUUID: ActionViewerCount,
		Settings:   map[string]any{"pollSeconds": 15},
	})
	if host.timers[timerPoll] != 15000 {
		t.Fatalf("expected poll timer 15000ms, got %d", host.timers[timerPoll])
	}
	_ = p.OnTimer(TimerEvent{TimerID: timerPoll})
	if v := host.lastVisual(t, "viewers-1"); v.Subtitle == nil || *v.Subtitle != "1.25K" {
		t.Fatalf("expected viewer count 1.25K, got %+v", v)
	}
}

func TestDefaultClientIDNotPersistedAndCustomClientIDMasked(t *testing.T) {
	if DefaultClientID == "" {
		t.Skip("DefaultClientID is empty")
	}

	host := newFakeHost()
	p := NewPlugin(host)

	// Saving settings without a custom clientId uses DefaultClientID internally and stores "".
	if err := p.HandleGlobalSettings(map[string]any{}); err != nil {
		t.Fatalf("HandleGlobalSettings(empty) error = %v", err)
	}
	if got := host.globalSettings[SettingClientID]; got != "" {
		t.Fatalf("expected %q persisted as empty when using DefaultClientID, got %v", SettingClientID, got)
	}
	if p.client.EffectiveClientID() != DefaultClientID {
		t.Fatalf("EffectiveClientID() = %q, want %q", p.client.EffectiveClientID(), DefaultClientID)
	}

	// Saving a custom clientId persists it for the masked OS keyring entry.
	if err := p.HandleGlobalSettings(map[string]any{
		SettingClientID: "custom-client-id",
	}); err != nil {
		t.Fatalf("HandleGlobalSettings(custom) error = %v", err)
	}
	if got := host.globalSettings[SettingClientID]; got != "custom-client-id" {
		t.Fatalf("expected custom clientId persisted, got %v", got)
	}
	if p.client.EffectiveClientID() != "custom-client-id" {
		t.Fatalf("EffectiveClientID() = %q, want %q", p.client.EffectiveClientID(), "custom-client-id")
	}

	// Clearing the custom clientId reverts to DefaultClientID and stores "".
	if err := p.HandleGlobalSettings(map[string]any{
		SettingClientID: "",
	}); err != nil {
		t.Fatalf("HandleGlobalSettings(clear) error = %v", err)
	}
	if got := host.globalSettings[SettingClientID]; got != "" {
		t.Fatalf("expected cleared clientId persisted as empty, got %v", got)
	}
	if p.client.EffectiveClientID() != DefaultClientID {
		t.Fatalf("EffectiveClientID() = %q, want %q", p.client.EffectiveClientID(), DefaultClientID)
	}
}

func TestOnStartConnectsEventSubAndPublishesRewards(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)
	host.handler = func(req HTTPRequest) HTTPResponse {
		if req.Method == "GET" && strings.Contains(req.URL, "/oauth2/validate") {
			return validateAllScopesResponse()
		}
		if req.Method == "GET" && strings.Contains(req.URL, "/helix/channel_points/custom_rewards") {
			return HTTPResponse{
				Status: 200,
				Body: `{"data":[
					{"id":"r2","title":"Stretch","cost":500,"is_enabled":true,"is_paused":false},
					{"id":"r1","title":"Hydrate","cost":100,"is_enabled":true,"is_paused":true}
				]}`,
			}
		}
		return HTTPResponse{Status: 404, Body: `{}`}
	}

	p := NewPlugin(host)
	if err := p.OnStart(); err != nil {
		t.Fatalf("OnStart() error = %v", err)
	}

	if len(host.wsConnects) != 1 || host.wsConnects[0].URL != eventSubURL || host.wsConnects[0].ConnID != eventSubConnA {
		t.Fatalf("unexpected WSConnect calls: %+v", host.wsConnects)
	}

	opts := host.dynamicOptions[OptionsKeyRewards]
	if len(opts) != 2 {
		t.Fatalf("expected 2 dynamic reward options, got %+v", opts)
	}
	if opts[0].Label != "Hydrate (100 pts)" || opts[0].Value != "r1" {
		t.Fatalf("unexpected first reward option: %+v", opts[0])
	}
	if opts[1].Label != "Stretch (500 pts)" || opts[1].Value != "r2" {
		t.Fatalf("unexpected second reward option: %+v", opts[1])
	}
}

func TestEventSubLifecycleNotificationsReconnectAndWatchdog(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)

	var subscribed []string
	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "GET" && strings.Contains(req.URL, "/oauth2/validate"):
			return validateAllScopesResponse()
		case req.Method == "GET" && strings.Contains(req.URL, "/helix/channel_points/custom_rewards"):
			return HTTPResponse{Status: 200, Body: `{"data":[]}`}
		case req.Method == "POST" && strings.Contains(req.URL, "/helix/eventsub/subscriptions"):
			var body struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal([]byte(req.Body), &body)
			subscribed = append(subscribed, body.Type)
			return HTTPResponse{Status: 202, Body: `{"data":[{"status":"enabled"}]}`}
		case req.Method == "GET" && strings.Contains(req.URL, "/helix/streams"):
			return HTTPResponse{Status: 200, Body: `{"data":[{"viewer_count":42,"title":"Live!","game_name":"Coding"}]}`}
		default:
			return HTTPResponse{Status: 404, Body: `{}`}
		}
	}

	p := NewPlugin(host)
	_ = p.OnStart()
	_ = p.HandleEvent(ActionEvent{Type: "willAppear", Context: "shield-1", ActionUUID: ActionShieldMode})
	_ = p.HandleEvent(ActionEvent{Type: "willAppear", Context: "viewers-1", ActionUUID: ActionViewerCount})
	_ = p.HandleEvent(ActionEvent{
		Type:       "willAppear",
		Context:    "reward-1",
		ActionUUID: ActionChannelReward,
		Settings:   map[string]any{"rewardId": "r-es", "action": "toggle_pause"},
	})

	// Welcome triggers subscriptions and watchdog timer.
	welcome := `{"metadata":{"message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":30}}}`
	if err := p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: welcome}); err != nil {
		t.Fatalf("OnWSEvent(welcome) error = %v", err)
	}
	if len(subscribed) != 8 {
		t.Fatalf("expected 8 EventSub subscriptions, got %d: %v", len(subscribed), subscribed)
	}
	if host.timers[timerEventSubWatchdog] != 30000 {
		t.Fatalf("expected watchdog timer 30000ms, got %d", host.timers[timerEventSubWatchdog])
	}

	// Shield Mode begin/end notifications update tile immediately.
	shieldBegin := `{"metadata":{"message_type":"notification","subscription_type":"channel.shield_mode.begin"},"payload":{"event":{"broadcaster_user_id":"1001"}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: shieldBegin})
	if v := host.lastVisual(t, "shield-1"); v.Subtitle == nil || *v.Subtitle != "ACTIVE" {
		t.Fatalf("expected shield ACTIVE, got %+v", v)
	}
	shieldEnd := `{"metadata":{"message_type":"notification","subscription_type":"channel.shield_mode.end"},"payload":{"event":{"broadcaster_user_id":"1001"}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: shieldEnd})
	if v := host.lastVisual(t, "shield-1"); v.Subtitle == nil || *v.Subtitle != "Off" {
		t.Fatalf("expected shield Off, got %+v", v)
	}

	// Stream online/offline + channel.update.
	online := `{"metadata":{"message_type":"notification","subscription_type":"stream.online"},"payload":{"event":{"broadcaster_user_id":"1001"}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: online})
	if v := host.lastVisual(t, "viewers-1"); v.Subtitle == nil || *v.Subtitle != "42" {
		t.Fatalf("expected viewer count 42 after stream.online, got %+v", v)
	}
	chUpdate := `{"metadata":{"message_type":"notification","subscription_type":"channel.update"},"payload":{"event":{"broadcaster_user_id":"1001","title":"New Title","category_name":"Rust"}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: chUpdate})
	if got := p.streamCache["1001"]; got.Title != "New Title" || got.GameName != "Rust" {
		t.Fatalf("expected stream cache updated from channel.update, got %+v", got)
	}
	offline := `{"metadata":{"message_type":"notification","subscription_type":"stream.offline"},"payload":{"event":{"broadcaster_user_id":"1001"}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: offline})
	if v := host.lastVisual(t, "viewers-1"); v.Subtitle == nil || *v.Subtitle != "Offline" {
		t.Fatalf("expected Offline after stream.offline, got %+v", v)
	}

	// Reward add / update / remove notifications keep options and slots in sync.
	rewardAdd := `{"metadata":{"message_type":"notification","subscription_type":"channel.channel_points_custom_reward.add"},"payload":{"event":{"id":"r-es","title":"Drink","cost":250,"is_enabled":true,"is_paused":false}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: rewardAdd})
	if v := host.lastVisual(t, "reward-1"); v.Subtitle == nil || *v.Subtitle != "Active" {
		t.Fatalf("expected reward Active after add, got %+v", v)
	}
	if len(host.dynamicOptions[OptionsKeyRewards]) != 1 {
		t.Fatalf("expected 1 reward option after add, got %+v", host.dynamicOptions[OptionsKeyRewards])
	}
	rewardUpd := `{"metadata":{"message_type":"notification","subscription_type":"channel.channel_points_custom_reward.update"},"payload":{"event":{"id":"r-es","title":"Drink","cost":250,"is_enabled":true,"is_paused":true}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: rewardUpd})
	if v := host.lastVisual(t, "reward-1"); v.Subtitle == nil || *v.Subtitle != "Paused" {
		t.Fatalf("expected reward Paused after update, got %+v", v)
	}
	rewardRem := `{"metadata":{"message_type":"notification","subscription_type":"channel.channel_points_custom_reward.remove"},"payload":{"event":{"id":"r-es"}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: rewardRem})
	if v := host.lastVisual(t, "reward-1"); v.Subtitle == nil || *v.Subtitle != "Removed" {
		t.Fatalf("expected reward Removed after remove, got %+v", v)
	}
	if len(host.dynamicOptions[OptionsKeyRewards]) != 0 {
		t.Fatalf("expected 0 reward options after remove, got %+v", host.dynamicOptions[OptionsKeyRewards])
	}

	// Zero-downtime session_reconnect handoff swaps connA -> connB without re-subscribing.
	subsBefore := len(subscribed)
	reconn := `{"metadata":{"message_type":"session_reconnect"},"payload":{"session":{"id":"sess-1","reconnect_url":"wss://eventsub.wss.twitch.tv/ws?token=abc"}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: reconn})
	if len(host.wsConnects) != 2 || host.wsConnects[1].ConnID != eventSubConnB {
		t.Fatalf("expected pending connect on %s, got %+v", eventSubConnB, host.wsConnects)
	}
	welcomeB := `{"metadata":{"message_type":"session_welcome"},"payload":{"session":{"id":"sess-2","keepalive_timeout_seconds":30}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnB, Event: "message", Data: welcomeB})
	if len(subscribed) != subsBefore {
		t.Fatalf("expected no re-subscriptions on reconnect handoff, got %d vs %d", len(subscribed), subsBefore)
	}
	if len(host.wsClosed) == 0 || host.wsClosed[len(host.wsClosed)-1] != eventSubConnA {
		t.Fatalf("expected old conn %s closed after handoff, got %v", eventSubConnA, host.wsClosed)
	}

	// Drop on active connB schedules exponential backoff reconnect.
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnB, Event: "closed", Error: "network drop"})
	if host.timers[timerEventSubReconnect] != 5000 {
		t.Fatalf("expected initial reconnect backoff 5000ms, got %d", host.timers[timerEventSubReconnect])
	}
	_ = p.OnTimer(TimerEvent{TimerID: timerEventSubReconnect})
	if len(host.wsConnects) != 3 {
		t.Fatalf("expected reconnect dial on timer, got %+v", host.wsConnects)
	}

	// Keepalive watchdog forces reconnect after keepalive + grace elapsed.
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnB, Event: "message", Data: welcomeB})
	host.now = host.now.Add(50 * time.Second)
	connectsBefore := len(host.wsConnects)
	_ = p.OnTimer(TimerEvent{TimerID: timerEventSubWatchdog})
	if len(host.wsConnects) != connectsBefore+1 {
		t.Fatalf("expected watchdog to trigger reconnect, connects=%d want=%d", len(host.wsConnects), connectsBefore+1)
	}
}

func TestChannelRewardPressActionsForbiddenAndSignOut(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)

	reward := CustomReward{ID: "r1", Title: "Hydrate", Cost: 100, IsEnabled: true, IsPaused: false}
	forceForbidden := false

	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "GET" && strings.Contains(req.URL, "/oauth2/validate"):
			return validateAllScopesResponse()
		case req.Method == "GET" && strings.Contains(req.URL, "/helix/channel_points/custom_rewards"):
			if forceForbidden {
				return HTTPResponse{Status: 403, Body: `{"message":"missing scope"}`}
			}
			b, _ := json.Marshal(map[string]any{"data": []CustomReward{reward}})
			return HTTPResponse{Status: 200, Body: string(b)}
		case req.Method == "PATCH" && strings.Contains(req.URL, "/helix/channel_points/custom_rewards"):
			if forceForbidden {
				return HTTPResponse{Status: 403, Body: `{"message":"missing scope"}`}
			}
			var patch CustomRewardPatch
			_ = json.Unmarshal([]byte(req.Body), &patch)
			if patch.IsPaused != nil {
				reward.IsPaused = *patch.IsPaused
			}
			if patch.IsEnabled != nil {
				reward.IsEnabled = *patch.IsEnabled
			}
			b, _ := json.Marshal(map[string]any{"data": []CustomReward{reward}})
			return HTTPResponse{Status: 200, Body: string(b)}
		case req.Method == "POST" && strings.Contains(req.URL, "/oauth2/revoke"):
			return HTTPResponse{Status: 200}
		default:
			return HTTPResponse{Status: 404, Body: `{}`}
		}
	}

	p := NewPlugin(host)
	_ = p.OnStart()

	cases := []struct {
		action string
		want   string
	}{
		{"toggle_pause", "Paused"},
		{"toggle_pause", "Active"},
		{"pause", "Paused"},
		{"unpause", "Active"},
		{"toggle_enable", "Disabled"},
		{"toggle_enable", "Active"},
		{"disable", "Disabled"},
		{"enable", "Active"},
	}
	for _, tc := range cases {
		_ = p.HandleEvent(ActionEvent{
			Type:       "keyDown",
			Context:    "rw-1",
			ActionUUID: ActionChannelReward,
			Settings:   map[string]any{"rewardId": "r1", "action": tc.action},
		})
		if v := host.lastVisual(t, "rw-1"); v.Subtitle == nil || *v.Subtitle != tc.want {
			t.Fatalf("action=%s: subtitle=%v, want %q", tc.action, v.Subtitle, tc.want)
		}
	}

	// 403 surfaces "Re-Auth" and stops hammering the endpoint.
	forceForbidden = true
	_ = p.HandleEvent(ActionEvent{
		Type:       "keyDown",
		Context:    "rw-1",
		ActionUUID: ActionChannelReward,
		Settings:   map[string]any{"rewardId": "r1", "action": "pause"},
	})
	if v := host.lastVisual(t, "rw-1"); v.Subtitle == nil || *v.Subtitle != "Re-Auth" {
		t.Fatalf("expected Re-Auth subtitle on 403, got %+v", v)
	}

	// Sign-out closes EventSub and clears cached dynamic options.
	if err := p.HandleConfigAction(ConfigActionEvent{Action: SettingAuthSignOut}); err != nil {
		t.Fatalf("HandleConfigAction(signOut) error = %v", err)
	}
	if len(host.dynamicOptions[OptionsKeyRewards]) != 0 {
		t.Fatalf("expected rewards dynamic options cleared on sign-out, got %+v", host.dynamicOptions[OptionsKeyRewards])
	}
	if len(host.wsClosed) == 0 {
		t.Fatalf("expected EventSub WebSocket closed on sign-out")
	}
}

func TestValidateTokenDetectsMissingScopeAndReAuthorizes(t *testing.T) {
	host := newFakeHost()
	// Simulate an upgraded v0.1.x session with no persisted scopes.
	host.globalSettings = map[string]any{
		SettingClientID:     "test-client-id",
		SettingAccessToken:  "tok-old",
		SettingRefreshToken: "ref-old",
		SettingExpiresAt:    float64(host.now.Unix() + 3600),
		SettingUserID:       "1001",
		SettingUserLogin:    "streamer",
		SettingDisplayName:  "Streamer",
	}

	oldScopes := []string{
		"channel:manage:broadcast",
		"channel:edit:commercial",
		"clips:edit",
		"user:write:chat",
		"moderator:manage:chat_messages",
		"moderator:manage:chat_settings",
		"moderator:manage:shield_mode",
	}

	var subscribed []string
	var rewardGetCalls int
	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "GET" && strings.Contains(req.URL, "/oauth2/validate"):
			b, _ := json.Marshal(ValidateResponse{
				ClientID:  "test-client-id",
				Login:     "streamer",
				UserID:    "1001",
				ExpiresIn: 3600,
				Scopes:    oldScopes,
			})
			return HTTPResponse{Status: 200, Body: string(b)}
		case req.Method == "POST" && strings.Contains(req.URL, "/helix/eventsub/subscriptions"):
			var body struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal([]byte(req.Body), &body)
			subscribed = append(subscribed, body.Type)
			return HTTPResponse{Status: 202, Body: `{"data":[{"status":"enabled"}]}`}
		case req.Method == "GET" && strings.Contains(req.URL, "/helix/channel_points/custom_rewards"):
			rewardGetCalls++
			return HTTPResponse{Status: 200, Body: `{"data":[{"id":"r1","title":"Hydrate","cost":100,"is_enabled":true,"is_paused":false}]}`}
		case req.Method == "POST" && strings.Contains(req.URL, "/oauth2/device"):
			return HTTPResponse{Status: 200, Body: `{"device_code":"dev-2","user_code":"ABCD-EFGH","verification_uri":"https://www.twitch.tv/activate","expires_in":600,"interval":5}`}
		case req.Method == "POST" && strings.Contains(req.URL, "/oauth2/token"):
			b, _ := json.Marshal(TokenResponse{
				AccessToken:  "tok-new",
				RefreshToken: "ref-new",
				ExpiresIn:    14400,
				Scope:        strings.Fields(requiredScopes),
			})
			return HTTPResponse{Status: 200, Body: string(b)}
		case req.Method == "GET" && strings.Contains(req.URL, "/helix/users"):
			return HTTPResponse{Status: 200, Body: `{"data":[{"id":"1001","login":"streamer","display_name":"Streamer"}]}`}
		default:
			return HTTPResponse{Status: 404, Body: `{}`}
		}
	}

	p := NewPlugin(host)
	_ = p.HandleEvent(ActionEvent{
		Type:       "willAppear",
		Context:    "rw-1",
		ActionUUID: ActionChannelReward,
		Settings:   map[string]any{"rewardId": "r1"},
	})
	if err := p.OnStart(); err != nil {
		t.Fatalf("OnStart() error = %v", err)
	}

	status := settingString(host.globalSettings, SettingAuthStatus)
	if !strings.Contains(status, "Re-authorization needed") || !strings.Contains(status, "channel:manage:redemptions") {
		t.Fatalf("expected re-auth status mentioning missing scope, got %q", status)
	}
	btnMap, _ := host.globalSettings[SettingAuthConnect].(map[string]any)
	if btnMap["label"] != "Re-Authorize with Twitch" {
		t.Fatalf("expected Re-Authorize with Twitch button, got %+v", btnMap)
	}
	if v := host.lastVisual(t, "rw-1"); v.Subtitle == nil || *v.Subtitle != "Re-Auth" {
		t.Fatalf("expected reward tile Re-Auth, got %+v", v)
	}
	if rewardGetCalls != 0 {
		t.Fatalf("expected 0 reward GET calls while scope missing, got %d", rewardGetCalls)
	}

	// EventSub subscribes only to the 5 non-reward topics while scope is missing.
	welcome := `{"metadata":{"message_type":"session_welcome"},"payload":{"session":{"id":"sess-old","keepalive_timeout_seconds":30}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: welcome})
	if len(subscribed) != 5 {
		t.Fatalf("expected 5 EventSub subscriptions without redemptions scope, got %d: %v", len(subscribed), subscribed)
	}

	// Clicking Re-Authorize starts Device Code Flow without signing out; canceling preserves session.
	if err := p.HandleConfigAction(ConfigActionEvent{Action: SettingAuthConnect}); err != nil {
		t.Fatalf("HandleConfigAction(reauth) error = %v", err)
	}
	if !p.client.Auth().IsSignedIn() {
		t.Fatal("expected existing session preserved during re-auth")
	}
	if err := p.HandleConfigAction(ConfigActionEvent{Action: SettingAuthConnect}); err != nil {
		t.Fatalf("HandleConfigAction(cancel reauth) error = %v", err)
	}
	if !strings.Contains(settingString(host.globalSettings, SettingAuthStatus), "Re-authorization needed") {
		t.Fatalf("expected canceling re-auth to restore re-auth status, got %q", settingString(host.globalSettings, SettingAuthStatus))
	}

	// Completing re-auth upgrades scopes, reloads rewards, and re-subscribes all 8 EventSub topics.
	subscribed = nil
	if err := p.HandleConfigAction(ConfigActionEvent{Action: SettingAuthConnect}); err != nil {
		t.Fatalf("HandleConfigAction(reauth 2) error = %v", err)
	}
	_ = p.OnTimer(TimerEvent{TimerID: timerAuth})
	btnMap, _ = host.globalSettings[SettingAuthConnect].(map[string]any)
	if btnMap["label"] != "Verify Connection" {
		t.Fatalf("expected Verify Connection button after re-auth, got %+v", btnMap)
	}
	if rewardGetCalls != 1 {
		t.Fatalf("expected rewards fetched after re-auth, got %d", rewardGetCalls)
	}
	welcomeNew := `{"metadata":{"message_type":"session_welcome"},"payload":{"session":{"id":"sess-new","keepalive_timeout_seconds":30}}}`
	_ = p.OnWSEvent(WSEvent{ConnID: eventSubConnA, Event: "message", Data: welcomeNew})
	if len(subscribed) != 8 {
		t.Fatalf("expected 8 EventSub subscriptions after re-auth, got %d: %v", len(subscribed), subscribed)
	}
}

func TestValidateTokenDetectsExpiredSessionOn401AndFailedRefresh(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)
	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "GET" && strings.Contains(req.URL, "/oauth2/validate"):
			return HTTPResponse{Status: 401, Body: `{"status":401,"message":"invalid access token"}`}
		case req.Method == "POST" && strings.Contains(req.URL, "/oauth2/token"):
			return HTTPResponse{Status: 400, Body: `{"status":400,"message":"Invalid refresh token"}`}
		default:
			return HTTPResponse{Status: 404, Body: `{}`}
		}
	}

	p := NewPlugin(host)
	_ = p.HandleEvent(ActionEvent{Type: "willAppear", Context: "v1", ActionUUID: ActionViewerCount})
	if err := p.OnStart(); err != nil {
		t.Fatalf("OnStart() error = %v", err)
	}

	if p.client.Auth().IsSignedIn() {
		t.Fatal("expected dead session cleared on 401 + failed refresh")
	}
	if got := p.client.EffectiveClientID(); got != "test-client-id" {
		t.Fatalf("expected ClientID preserved, got %q", got)
	}
	status := settingString(host.globalSettings, SettingAuthStatus)
	if !strings.Contains(status, "Session expired") {
		t.Fatalf("expected Session expired status, got %q", status)
	}
	btnMap, _ := host.globalSettings[SettingAuthConnect].(map[string]any)
	if btnMap["label"] != "Sign In with Twitch" {
		t.Fatalf("expected Sign In with Twitch button, got %+v", btnMap)
	}
	if len(host.wsConnects) != 0 {
		t.Fatalf("expected EventSub not started for expired session, got %+v", host.wsConnects)
	}
	if v := host.lastVisual(t, "v1"); v.Subtitle == nil || *v.Subtitle != "Sign In" {
		t.Fatalf("expected active tile to show Sign In, got %+v", v)
	}
}

func TestValidateTokenTransientErrorPreservesSession(t *testing.T) {
	host := newFakeHost()
	seedSignedInHost(host)
	host.handler = func(req HTTPRequest) HTTPResponse {
		switch {
		case req.Method == "GET" && strings.Contains(req.URL, "/oauth2/validate"):
			return HTTPResponse{Error: "network timeout"}
		case req.Method == "GET" && strings.Contains(req.URL, "/helix/channel_points/custom_rewards"):
			return HTTPResponse{Status: 200, Body: `{"data":[]}`}
		default:
			return HTTPResponse{Status: 404, Body: `{}`}
		}
	}

	p := NewPlugin(host)
	if err := p.OnStart(); err != nil {
		t.Fatalf("OnStart() error = %v", err)
	}
	if !p.client.Auth().IsSignedIn() {
		t.Fatal("expected transient validate error to preserve session")
	}
	if len(host.wsConnects) != 1 {
		t.Fatalf("expected EventSub to still connect on transient validate error, got %+v", host.wsConnects)
	}
}
