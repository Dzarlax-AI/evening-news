package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go/extractor"
	"github.com/chromedp/cdproto"
	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
)

type nativeFixtureCommand struct{ method, session string }

type nativeFixture struct {
	budgetMu                                                                                                           sync.Mutex
	budgetNext                                                                                                         int
	budgetRevokeDelay                                                                                                  time.Duration
	budgetReceipts                                                                                                     map[string]nativeBudgetReceipt
	responsePolicy, failResponse, stallResponse, exhaustBudgetOnFulfill                                                bool
	pausedHeaders                                                                                                      []nativeResponseHeader
	responseParams                                                                                                     map[string]any
	responseSessions                                                                                                   []string
	popupOnFulfill                                                                                                     string
	popupHeaders                                                                                                       any
	childGuardFail, childRequestURL, childDetach                                                                       string
	childWire, childRequestBurst, childResumes                                                                         int
	childNested                                                                                                        bool
	commands                                                                                                           []nativeFixtureCommand
	mu                                                                                                                 sync.Mutex
	contexts, targets                                                                                                  map[string]bool
	methods                                                                                                            []string
	proxyAuth                                                                                                          map[string]any
	status                                                                                                             int
	childStatus                                                                                                        int
	childEvents                                                                                                        []nativeFixtureChild
	pendingChildRequests, failChildClose, denyChildClose, keepChildOnClose                                             bool
	invalidChildReceipt                                                                                                bool
	closedChildTargets                                                                                                 []string
	childEventsAtRuntime, leakChild                                                                                    bool
	unsafeEvent                                                                                                        string
	downloadFrame                                                                                                      string
	navigateDownload, statusAfterFailure, sameRequestNoFrame                                                           bool
	navigationError, loadingFailure, loadingFailureType, loadingFailureFrame                                           string
	responseFailureFrame, responseFailureURL                                                                           string
	evaluationException                                                                                                bool
	requestBurst                                                                                                       int
	pausedBurst                                                                                                        int
	runtimePausedBurst                                                                                                 int
	policyEventAt, authEventAt                                                                                         int
	authEventBurst                                                                                                     int
	frameBurst                                                                                                         int
	largeWireEvent, largeDOM                                                                                           bool
	pauseEventFlood                                                                                                    int
	pauseEventInterval                                                                                                 time.Duration
	continueDelay                                                                                                      time.Duration
	policyRPCDelay, authRPCDelay                                                                                       time.Duration
	failContinueRequest                                                                                                bool
	requestURL                                                                                                         string
	detachAfterPaused                                                                                                  bool
	detachOverride                                                                                                     bool
	detachMalformed                                                                                                    bool
	detachEnvelope, detachSession                                                                                      string
	overflowAfterRequestBudget                                                                                         bool
	eventFlood                                                                                                         int
	cleanupEventFlood                                                                                                  int
	authSource, authOrigin                                                                                             string
	empty, dropReply, failCleanup, failStopLoading, failContextReceipt, failTargetReceipt, disconnect                  bool
	discoveryUnavailable                                                                                               bool
	failCreateContext, failCreateTarget, failAttach                                                                    bool
	failNavigate, failEvaluate                                                                                         bool
	discoveryID                                                                                                        string
	discoveryDelay                                                                                                     time.Duration
	contextsDelay                                                                                                      time.Duration
	lateAppendAfter                                                                                                    time.Duration
	evaluationStarted                                                                                                  time.Time
	targetCrashed                                                                                                      bool
	foreignDetachOnNavigate                                                                                            bool
	changeGenerationOnCrash, disconnectOnCrash, unavailableOnCrash, foreignTargetCrash, hangStopLoading, detachOnCrash bool
	navigated                                                                                                          chan struct{}
	navigateStarts                                                                                                     chan struct{}
	navigateDelay                                                                                                      time.Duration
	resourceIDs                                                                                                        atomic.Uint64
	server                                                                                                             *httptest.Server
}

// newNativeFixture emulates CDP lifecycle and a separate budget control plane while retaining a
// foreign sentinel.
func newNativeFixture(t *testing.T) *nativeFixture {
	t.Helper()
	f := &nativeFixture{contexts: map[string]bool{}, targets: map[string]bool{"foreign-sentinel": true}, status: 200, navigated: make(chan struct{}), navigateStarts: make(chan struct{}, 16), discoveryID: "native"}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/render-budgets") {
			f.serveBudget(w, r)
			return
		}

		if r.URL.Path == "/json/version" {
			f.mu.Lock()
			unavailable := f.discoveryUnavailable
			id, delay := f.discoveryID, f.discoveryDelay
			f.mu.Unlock()
			if unavailable {
				w.WriteHeader(502)
				return
			}
			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprintf(w, `{"webSocketDebuggerUrl":"ws://untrusted.example/devtools/browser/%s"}`, id)
			return
		}
		conn, _, _, err := ws.UpgradeHTTP(r, w)
		if err != nil {
			return
		}
		defer conn.Close()
		var writeMu sync.Mutex
		write := func(v any) bool {
			writeMu.Lock()
			defer writeMu.Unlock()
			data, e := json.Marshal(v)
			return e == nil && wsutil.WriteServerMessage(conn, ws.OpText, data) == nil
		}
		id := f.resourceIDs.Add(1)
		contextID, targetID, sessionID := fmt.Sprintf("owned-context-%d", id), fmt.Sprintf("owned-target-%d", id), "owned-session"
		var childTargets []string
		childSessions := map[string]string{}
		childKinds := map[string]string{}
		nestedEmitted := false
		childrenEmitted := false
		emitChildren := func() bool {
			if childrenEmitted {
				return true
			}
			childrenEmitted = true
			for i, child := range f.childEvents {
				childContext, childTarget, childSession := contextID, fmt.Sprintf("child-target-%d-%d", id, i), fmt.Sprintf("child-session-%d", i)
				if child.context != "" {
					childContext = child.context
				}
				if child.target != "" {
					childTarget = child.target
				}
				if child.session != "" {
					childSession = child.session
				}
				params := map[string]any{"sessionId": childSession, "waitingForDebugger": child.paused,
					"targetInfo": map[string]any{"targetId": childTarget, "type": child.kind, "browserContextId": childContext}}
				if child.malformed {
					delete(params, "sessionId")
				}
				if childContext == contextID && child.envelope == "" && childTarget != targetID {
					f.targets[childTarget] = true
					childTargets = append(childTargets, childTarget)
					childSessions[childSession] = childTarget
					childKinds[childSession] = child.kind
				}
				envelope := sessionID
				if child.envelope != "" {
					envelope = child.envelope
				}
				if f.pendingChildRequests && child.kind == "iframe" {
					write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": sessionID, "params": map[string]string{"requestId": childTarget, "type": "Document", "frameId": childTarget}})
				}
				if !write(map[string]any{"method": "Target.attachedToTarget", "sessionId": envelope, "params": params}) {
					return false
				}
				if child.activity != "" && !write(map[string]any{"method": child.activity, "sessionId": childSession, "params": map[string]any{}}) {
					return false
				}
			}
			return true
		}
		documentResponses := map[string]bool{}
		type document struct {
			session, frame, networkID string
			status                    int
		}
		paused := map[string]document{}
		pauseDocument := func(d document, headers []nativeResponseHeader) bool {
			if !documentResponses[d.session] {
				t.Error("document response interception missing")
				return false
			}
			if headers == nil {
				headers = []nativeResponseHeader{{"Content-Type", "text/html"}, {"Content-Security-Policy", "default-src 'self'"}}
			}
			fetchID := "fetch-" + d.networkID
			paused[fetchID] = d
			return write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": d.session, "params": map[string]string{
				"requestId": d.networkID, "frameId": d.frame, "type": "Document",
			}}) && write(map[string]any{"method": "Fetch.requestPaused", "sessionId": d.session, "params": map[string]any{
				"requestId": fetchID, "networkId": d.networkID, "frameId": d.frame, "resourceType": "Document",
				"request": map[string]string{"url": "https://origin.example/"}, "responseStatusCode": d.status,
				"responseStatusText": http.StatusText(d.status), "responseHeaders": headers,
			}})
		}
		finishDocument := func(d document) bool {
			if !write(map[string]any{"method": "Network.responseReceived", "sessionId": d.session, "params": map[string]any{
				"requestId": d.networkID, "frameId": d.frame, "type": "Document", "response": map[string]any{"status": d.status, "headers": map[string]string{}},
			}}) || !write(map[string]any{"method": "Network.loadingFinished", "sessionId": d.session, "params": map[string]any{
				"requestId": d.networkID, "encodedDataLength": 0,
			}}) {
				return false
			}
			if d.frame != "main-frame" {
				return true
			}
			if f.childStatus != 0 && len(f.childEvents) == 0 {
				return write(map[string]any{"method": "Page.frameAttached", "sessionId": sessionID, "params": map[string]string{
					"frameId": "child-frame", "parentFrameId": "main-frame",
				}}) && pauseDocument(document{sessionID, "child-frame", "child-request", f.childStatus}, nil)
			}
			return f.childEventsAtRuntime || emitChildren()
		}

		emittedRequests := 0
		emitPaused := func(id string) bool {
			requestURL := f.requestURL
			if requestURL == "" {
				requestURL = "https://origin.example/fixture"
			}
			return write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": sessionID, "params": map[string]string{"requestId": id, "type": "XHR", "frameId": "main-frame"}}) &&
				write(map[string]any{"method": "Fetch.requestPaused", "sessionId": sessionID, "params": map[string]any{"requestId": id, "request": map[string]string{"url": requestURL}}})
		}
		nextRequest := func() bool {
			if emittedRequests >= f.requestBurst {
				return true
			}
			id := fmt.Sprint(emittedRequests)
			emittedRequests++
			return emitPaused(id)
		}
		for {
			data, _, e := wsutil.ReadClientData(conn)
			if e != nil {
				return
			}
			var msg struct {
				ID      int64          `json:"id"`
				Session string         `json:"sessionId"`
				Method  string         `json:"method"`
				Params  map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &msg) != nil {
				return
			}
			f.mu.Lock()
			f.methods = append(f.methods, msg.Method)
			f.commands = append(f.commands, nativeFixtureCommand{msg.Method, msg.Session})
			result := map[string]any{}
			reply := true
			var fulfilled *document
			protocolErr := false
			responseDelay := time.Duration(0)
			authBurst := 0
			switch msg.Method {
			case "Target.createBrowserContext":
				if msg.Params["proxyServer"] != "http://gateway.test:3128" || msg.Params["proxyBypassList"] != "<-loopback>" || msg.Params["disposeOnDetach"] != true {
					t.Errorf("missing native proxy/context isolation: %+v", msg.Params)
				}
				f.contexts[contextID] = true
				result["browserContextId"] = contextID
				protocolErr = f.failCreateContext
				if f.dropReply {
					reply = false
				}
			case "Target.createTarget":
				f.targets[targetID] = true
				result["targetId"] = targetID
				protocolErr = f.failCreateTarget
			case "Target.attachToTarget":
				result["sessionId"] = sessionID
				protocolErr = f.failAttach
			case "Page.getFrameTree":
				frame := "main-frame"
				if childSessions[msg.Session] != "" {
					frame = childSessions[msg.Session]
				}
				result["frameTree"] = map[string]any{"frame": map[string]string{"id": frame}}
			case "Target.disposeBrowserContext":
				for i := 0; i < f.cleanupEventFlood; i++ {
					if !write(map[string]any{"method": "Network.dataReceived", "sessionId": sessionID, "params": map[string]any{"requestId": fmt.Sprint(i), "encodedDataLength": 0}}) {
						f.mu.Unlock()
						return
					}
				}
				f.cleanupEventFlood = 0
				if f.failCleanup {
					protocolErr = true
				} else {
					delete(f.contexts, contextID)
					delete(f.targets, targetID)
					if !f.leakChild {
						for _, child := range childTargets {
							delete(f.targets, child)
						}
					}
				}
			case "Page.stopLoading":
				protocolErr = f.failStopLoading
				if f.hangStopLoading {
					reply = false
				}
			case "Target.closeTarget":
				if msg.Params["targetId"] == "foreign-sentinel" {
					t.Error("foreign target closed")
				}
				closing := fmt.Sprint(msg.Params["targetId"])
				isChild := false
				for _, child := range childTargets {
					if child == closing {
						isChild = true
					}
				}
				result["success"] = true
				if isChild {
					f.closedChildTargets = append(f.closedChildTargets, closing)
					protocolErr = f.failChildClose
					result["success"] = !f.denyChildClose
				}
				if !isChild || (!f.failChildClose && !f.denyChildClose && !f.keepChildOnClose && !f.leakChild) {
					delete(f.targets, closing)
					if isChild && f.pendingChildRequests {
						write(map[string]any{"method": "Network.loadingFailed", "sessionId": sessionID, "params": map[string]string{"requestId": closing, "errorText": "net::ERR_ABORTED"}})
					}
				}
			case "Target.getBrowserContexts":
				responseDelay = f.contextsDelay
				protocolErr = f.failContextReceipt
				ids := []string{}
				for id := range f.contexts {
					ids = append(ids, id)
				}
				result["browserContextIds"] = ids
			case "Browser.getVersion":
				result["product"] = "Chrome/123.0.0.0"
			case "Target.getTargets":
				protocolErr = f.failTargetReceipt
				infos := []any{}
				for id := range f.targets {
					infos = append(infos, map[string]string{"targetId": id})
				}
				result["targetInfos"] = infos
				if f.invalidChildReceipt && len(f.closedChildTargets) > 0 {
					delete(result, "targetInfos")
				}
			case "Fetch.enable":
				patterns, _ := msg.Params["patterns"].([]any)
				requests := false
				documentResponses[msg.Session] = false
				for _, raw := range patterns {
					pattern, _ := raw.(map[string]any)
					if pattern["urlPattern"] != "*" {
						continue
					}
					switch pattern["requestStage"] {
					case "Request":
						requests = requests || pattern["resourceType"] == nil
					case "Response":
						if pattern["resourceType"] == "Document" {
							documentResponses[msg.Session] = true
						}
					}
				}
				if !requests || !documentResponses[msg.Session] {
					protocolErr = true
					t.Error("missing wildcard request or document response interception")
				}
			case "Fetch.disable":
				delete(documentResponses, msg.Session)
			case "Page.navigate":
				if f.responsePolicy {
					result["frameId"] = "main-frame"
					if !pauseDocument(document{sessionID, "main-frame", "main-request", f.status}, f.pausedHeaders) {
						f.mu.Unlock()
						return
					}
					break
				}
				if !f.childEventsAtRuntime && !emitChildren() {
					f.mu.Unlock()
					return
				}
				if f.unsafeEvent != "" {
					write(map[string]any{"method": f.unsafeEvent, "sessionId": sessionID, "params": map[string]any{}})
				}
				protocolErr = f.failNavigate
				responseDelay = f.navigateDelay
				select {
				case f.navigateStarts <- struct{}{}:
				default:
				}
				result["frameId"] = "main-frame"
				if f.navigateDownload {
					result["isDownload"] = true
					result["errorText"] = "net::ERR_ABORTED"
				} else if f.navigationError != "" {
					result["errorText"] = f.navigationError
				}
				select {
				case <-f.navigated:
				default:
					close(f.navigated)
				}
				event := map[string]any{"method": "Network.responseReceived", "sessionId": sessionID, "params": map[string]any{"requestId": "main-request", "frameId": "main-frame", "type": "Document", "response": map[string]any{"status": f.status, "headers": map[string]string{"Retry-After": "30"}}}}
				if f.sameRequestNoFrame {
					params := event["params"].(map[string]any)
					delete(params, "frameId")
					params["requestId"] = "failure-request"
				}
				if f.targetCrashed {
					f.targetCrashed = false
					if f.changeGenerationOnCrash {
						f.discoveryID = "replacement"
					}
					if f.unavailableOnCrash {
						f.discoveryUnavailable = true
					}
					eventSession := sessionID
					if f.foreignTargetCrash {
						eventSession = "foreign-session"
					}
					event = map[string]any{"method": "Inspector.targetCrashed", "sessionId": eventSession, "params": map[string]any{}}
				}
				if f.authSource != "" {
					event = map[string]any{"method": "Fetch.authRequired", "sessionId": sessionID, "params": map[string]any{"requestId": "auth", "authChallenge": map[string]string{"source": f.authSource, "origin": f.authOrigin}}}
				}
				if f.loadingFailure != "" {
					frame, kind := f.loadingFailureFrame, f.loadingFailureType
					if frame == "" {
						frame = "main-frame"
					}
					if kind == "" {
						kind = "Document"
					}
					write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": sessionID, "params": map[string]string{"requestId": "failure-request", "frameId": frame, "type": kind}})
				}
				if !f.statusAfterFailure && !write(event) {
					f.mu.Unlock()
					return
				}
				if f.foreignDetachOnNavigate {
					if !write(map[string]any{"method": "Target.detachedFromTarget", "sessionId": "foreign-session", "params": map[string]string{"sessionId": sessionID}}) {
						f.mu.Unlock()
						return
					}
					f.foreignDetachOnNavigate = false
				}
				if event["method"] == "Inspector.targetCrashed" && f.foreignTargetCrash {
					if !write(map[string]any{"method": "Network.responseReceived", "sessionId": sessionID, "params": map[string]any{"requestId": "main-request", "frameId": "main-frame", "type": "Document", "response": map[string]any{"status": f.status, "headers": map[string]string{}}}}) {
						f.mu.Unlock()
						return
					}
				}
				if event["method"] == "Inspector.targetCrashed" && f.detachOnCrash {
					if !write(map[string]any{"method": "Target.detachedFromTarget", "sessionId": sessionID, "params": map[string]string{"sessionId": sessionID}}) {
						f.mu.Unlock()
						return
					}
				}
				if f.disconnectOnCrash && event["method"] == "Inspector.targetCrashed" {
					f.mu.Unlock()
					return
				}
				if f.childStatus != 0 || f.downloadFrame == "child-frame" {
					write(map[string]any{"method": "Page.frameAttached", "sessionId": sessionID, "params": map[string]string{"frameId": "child-frame", "parentFrameId": "main-frame"}})
				}
				if f.childStatus != 0 {
					write(map[string]any{"method": "Network.responseReceived", "sessionId": sessionID, "params": map[string]any{"requestId": "child-request", "frameId": "child-frame", "type": "Document", "response": map[string]any{"status": f.childStatus, "headers": map[string]string{}}}})
				}
				if f.responseFailureFrame != "" && documentResponses[sessionID] {
					frame := f.responseFailureFrame
					write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": sessionID, "params": map[string]string{"requestId": "failed-document", "frameId": frame, "type": "Document"}})
					params := map[string]any{"requestId": "failed-fetch", "networkId": "failed-document", "frameId": frame, "resourceType": "Document", "responseErrorReason": "Failed",
						"request": map[string]string{"url": f.responseFailureURL}}
					write(map[string]any{"method": "Fetch.requestPaused", "sessionId": sessionID, "params": params})
					write(map[string]any{"method": "Network.loadingFailed", "sessionId": sessionID, "params": map[string]string{"requestId": "failed-document", "errorText": "net::ERR_FAILED"}})
				}
				if f.downloadFrame != "" {
					write(map[string]any{"method": "Browser.downloadWillBegin", "params": map[string]string{"frameId": f.downloadFrame}})
				}
				if f.loadingFailure != "" {
					write(map[string]any{"method": "Network.loadingFailed", "sessionId": sessionID, "params": map[string]string{"requestId": "failure-request", "errorText": f.loadingFailure}})
				}
				if f.statusAfterFailure && !write(event) {
					f.mu.Unlock()
					return
				}
				if !nextRequest() {
					f.mu.Unlock()
					return
				}
				if f.overflowAfterRequestBudget {
					for i := 0; i < 129; i++ {
						if !write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": sessionID, "params": map[string]string{"requestId": fmt.Sprintf("budget-%d", i), "type": "XHR", "frameId": "main-frame"}}) {
							f.mu.Unlock()
							return
						}
					}
					for i := 0; i < 1024; i++ {
						if !write(map[string]any{"method": "Network.dataReceived", "sessionId": sessionID, "params": map[string]any{"requestId": fmt.Sprint(i), "encodedDataLength": 0}}) {
							f.mu.Unlock()
							return
						}
					}
					f.overflowAfterRequestBudget = false
				}
				for i := 0; i < f.pausedBurst; i++ {
					if i+1 == f.policyEventAt {
						if !write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": sessionID, "params": map[string]string{"requestId": fmt.Sprintf("burst-%d", i), "type": "XHR", "frameId": "main-frame"}}) ||
							!write(map[string]any{"method": "Fetch.requestPaused", "sessionId": sessionID, "params": map[string]any{"requestId": fmt.Sprintf("burst-%d", i), "request": map[string]string{"url": "http://127.0.0.1/blocked"}}}) {
							f.mu.Unlock()
							return
						}
						continue
					}
					if i+1 == f.authEventAt {
						if !write(map[string]any{"method": "Fetch.authRequired", "sessionId": sessionID, "params": map[string]any{"requestId": fmt.Sprintf("auth-%d", i), "authChallenge": map[string]string{"source": "Origin", "origin": "https://origin.example"}}}) {
							f.mu.Unlock()
							return
						}
						continue
					}
					if !emitPaused(fmt.Sprintf("burst-%d", i)) {
						f.mu.Unlock()
						return
					}
				}
				f.pausedBurst = 0
				if f.detachAfterPaused {
					envelope, detached := sessionID, sessionID
					if f.detachOverride {
						envelope, detached = f.detachEnvelope, f.detachSession
					}
					params := map[string]string{"sessionId": detached}
					if f.detachMalformed {
						params = map[string]string{}
					}
					write(map[string]any{"method": "Target.detachedFromTarget", "sessionId": envelope, "params": params})
					f.detachAfterPaused = false
				}
			case "Fetch.takeResponseBodyAsStream":
				result["stream"] = "owned-body-stream"
			case "IO.read":
				result["data"] = "<html><body>Original synthetic document</body></html>"
				result["eof"] = true
			case "Fetch.fulfillRequest", "Fetch.continueResponse":
				if f.responsePolicy {
					fetchID, _ := msg.Params["requestId"].(string)
					d, ok := paused[fetchID]
					if !ok || msg.Method != "Fetch.fulfillRequest" || msg.Session != d.session || msg.Params["responseCode"] != float64(d.status) {
						t.Error("expected matching session, request and status on document fulfillment")
						protocolErr = true
						break
					}
					delete(paused, fetchID)
					fulfilled = &d
				}
				if msg.Method == "Fetch.fulfillRequest" && f.exhaustBudgetOnFulfill {
					f.budgetMu.Lock()
					id := fmt.Sprintf("%032x", f.budgetNext)
					receipt := f.budgetReceipts[id]
					receipt.Exhausted = true
					f.budgetReceipts[id] = receipt
					f.budgetMu.Unlock()
				}
				f.responseParams = msg.Params
				f.responseSessions = append(f.responseSessions, msg.Session)
				protocolErr = f.failResponse
				reply = !f.stallResponse
			case "Fetch.continueRequest":
				if target := childSessions[msg.Session]; target != "" {
					if f.childDetach != "" {
						if f.childDetach == "gone" || f.childDetach == "gone-root" {
							delete(f.targets, target)
						}
						envelope := sessionID
						if f.childDetach == "gone-root" {
							envelope = ""
						}
						write(map[string]any{"method": "Target.detachedFromTarget", "sessionId": envelope, "params": map[string]string{"sessionId": msg.Session}})
					} else {
						write(map[string]any{"method": "Network.loadingFinished", "sessionId": msg.Session, "params": map[string]any{"requestId": msg.Params["requestId"], "encodedDataLength": 0}})
					}
				}
				responseDelay = f.continueDelay
				protocolErr = f.failContinueRequest
				f.failContinueRequest = false
				// Emit a burst while the request decision RPC is outstanding.
				for i := 0; i < f.pauseEventFlood; i++ {
					if !write(map[string]any{"method": "Network.dataReceived", "sessionId": sessionID, "params": map[string]any{"requestId": msg.Params["requestId"], "encodedDataLength": 0}}) {
						f.mu.Unlock()
						return
					}
					if f.pauseEventInterval > 0 {
						time.Sleep(f.pauseEventInterval)
					}
				}
				f.pauseEventFlood = 0
				// Pace completed zero-byte requests through protocol acknowledgements.
				// A burst before the navigate reply tests queue overload instead of
				// the cumulative request budget, depending on reader scheduling.
				if f.requestBurst > 0 {
					if !write(map[string]any{"method": "Network.loadingFinished", "sessionId": sessionID, "params": map[string]any{"requestId": msg.Params["requestId"], "encodedDataLength": 0}}) || !nextRequest() {
						f.mu.Unlock()
						return
					}
				}
			case "Fetch.continueWithAuth":
				responseDelay = f.authRPCDelay
				f.proxyAuth = msg.Params["authChallengeResponse"].(map[string]any)
				if f.proxyAuth["response"] == "ProvideCredentials" {
					write(map[string]any{"method": "Network.responseReceived", "sessionId": sessionID, "params": map[string]any{"frameId": "main-frame", "requestId": "main-request", "type": "Document", "response": map[string]any{"status": 200, "headers": map[string]string{}}}})
				}
			case "Fetch.failRequest":
				responseDelay = f.policyRPCDelay
			case "Runtime.runIfWaitingForDebugger":
				target := childSessions[msg.Session]
				if target == "" || childKinds[msg.Session] != "iframe" {
					t.Error("resumed a non-frame target")
					protocolErr = true
					break
				}
				for _, required := range []string{"Page.enable", "Network.enable", "Network.setBlockedURLs", "Fetch.enable", "Target.setAutoAttach"} {
					found := false
					for _, c := range f.commands {
						if c.session == msg.Session && c.method == required {
							found = true
						}
					}
					if !found {
						t.Errorf("frame resumed before %s", required)
					}
				}
				f.childResumes++
				if f.responsePolicy {
					status := f.childStatus
					if status == 0 {
						status = http.StatusOK
					}
					if !pauseDocument(document{msg.Session, target, "child-request", status}, nil) {
						f.mu.Unlock()
						return
					}
					break
				}
				write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": msg.Session, "params": map[string]string{"requestId": target, "frameId": target, "type": "Document"}})
				write(map[string]any{"method": "Network.responseReceived", "sessionId": msg.Session, "params": map[string]any{"requestId": target, "frameId": target, "type": "Document", "response": map[string]any{"status": 404, "headers": map[string]string{}}}})
				write(map[string]any{"method": "Network.loadingFinished", "sessionId": msg.Session, "params": map[string]any{"requestId": target, "encodedDataLength": 0}})
				if f.childWire > 0 {
					write(map[string]any{"method": "Network.dataReceived", "sessionId": msg.Session, "params": map[string]any{"requestId": target, "encodedDataLength": f.childWire}})
				}
				for n := 0; n < f.childRequestBurst; n++ {
					write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": msg.Session, "params": map[string]string{"requestId": fmt.Sprintf("child-burst-%d", n), "frameId": target, "type": "Fetch"}})
				}
				req := target + "-fetch"
				raw := f.childRequestURL
				if raw == "" {
					raw = "https://origin.example/frame-resource"
				}
				write(map[string]any{"method": "Network.requestWillBeSent", "sessionId": msg.Session, "params": map[string]string{"requestId": req, "frameId": target, "type": "Fetch"}})
				write(map[string]any{"method": "Fetch.requestPaused", "sessionId": msg.Session, "params": map[string]any{"requestId": req, "request": map[string]string{"url": raw}}})
				if f.childNested && !nestedEmitted {
					nestedEmitted = true
					nt, ns := "nested-"+target, "nested-session"
					f.targets[nt] = true
					childTargets = append(childTargets, nt)
					childSessions[ns] = nt
					childKinds[ns] = "iframe"
					write(map[string]any{"method": "Target.attachedToTarget", "sessionId": msg.Session, "params": map[string]any{"sessionId": ns, "waitingForDebugger": true, "targetInfo": map[string]string{"targetId": nt, "browserContextId": contextID, "type": "iframe"}}})
				}
			case "Runtime.evaluate":
				if f.childEventsAtRuntime && !emitChildren() {
					f.mu.Unlock()
					return
				}
				protocolErr = f.failEvaluate
				if f.disconnect {
					f.mu.Unlock()
					return
				}
				if f.eventFlood > 0 && !write(map[string]any{"method": "Fetch.authRequired", "sessionId": sessionID, "params": map[string]any{"requestId": "flood-auth", "authChallenge": map[string]string{"source": "Proxy", "origin": "http://gateway.test:3128"}}}) {
					f.mu.Unlock()
					return
				}
				for i := 0; i < f.frameBurst; i++ {
					if !write(map[string]any{"method": "Page.frameAttached", "sessionId": sessionID, "params": map[string]string{"frameId": fmt.Sprintf("child-%d", i), "parentFrameId": "main-frame"}}) {
						f.mu.Unlock()
						return
					}
				}
				f.frameBurst = 0
				if f.largeWireEvent {
					if !write(map[string]any{"method": "Network.dataReceived", "sessionId": sessionID, "params": map[string]any{"requestId": "oversized", "encodedDataLength": 6 * 1024 * 1024}}) {
						f.mu.Unlock()
						return
					}
					f.largeWireEvent = false
				}
				for i := 0; i < f.eventFlood; i++ {
					if !write(map[string]any{"method": "Network.dataReceived", "sessionId": sessionID, "params": map[string]any{"requestId": fmt.Sprint(i), "encodedDataLength": 0}}) {
						f.mu.Unlock()
						return
					}
				}
				f.eventFlood = 0
				for i := 0; i < f.runtimePausedBurst; i++ {
					if i+1 == f.policyEventAt {
						if !write(map[string]any{"method": "Fetch.requestPaused", "sessionId": sessionID, "params": map[string]any{"requestId": fmt.Sprintf("runtime-%d", i), "request": map[string]string{"url": "http://127.0.0.1/blocked"}}}) {
							f.mu.Unlock()
							return
						}
						continue
					}
					if i+1 == f.authEventAt {
						if !write(map[string]any{"method": "Fetch.authRequired", "sessionId": sessionID, "params": map[string]any{"requestId": fmt.Sprintf("runtime-auth-%d", i), "authChallenge": map[string]string{"source": "Origin", "origin": "https://origin.example"}}}) {
							f.mu.Unlock()
							return
						}
						continue
					}
					if !emitPaused(fmt.Sprintf("runtime-%d", i)) {
						f.mu.Unlock()
						return
					}
				}
				f.runtimePausedBurst = 0
				if i := f.policyEventAt + f.authEventAt; i > 0 {
					responseDelay = 25 * time.Millisecond
				}
				value := map[string]any{"ready": false}
				if !f.empty {
					now := time.Now()
					if f.evaluationStarted.IsZero() {
						f.evaluationStarted = now
					}
					html := `<html><body><article>Native browser fixture.</article></body></html>`
					if f.lateAppendAfter > 0 && now.Sub(f.evaluationStarted) >= f.lateAppendAfter {
						html = `<html><body><article>Native browser fixture.</article><article>Late second post.</article></body></html>`
					}
					value = map[string]any{"ready": true, "html": html, "bytes": len(html), "url": "https://origin.example/final"}
				}
				if f.largeDOM {
					f.largeDOM = false
					value = map[string]any{"ready": true, "tooLarge": true}
				}
				result["result"] = map[string]any{"value": value}
				if f.evaluationException {
					result["exceptionDetails"] = map[string]any{"text": "JS_CANARY", "exception": map[string]any{"description": "EXCEPTION_CANARY"}}
				}
				authBurst, f.authEventBurst = f.authEventBurst, 0
			case "Fetch.getResponseBody", "Network.setUserAgentOverride", "Emulation.setDeviceMetricsOverride", "Browser.close":
				t.Errorf("native path changed browser identity/body or closed browser: %s", msg.Method)
			}
			if childSessions[msg.Session] != "" && msg.Method == f.childGuardFail {
				protocolErr = true
			}
			f.mu.Unlock()
			if reply {
				if responseDelay > 0 {
					time.Sleep(responseDelay)
				}
				response := map[string]any{"id": msg.ID, "result": result}
				if protocolErr {
					delete(response, "result")
					response["error"] = map[string]any{"code": -32000, "message": "cleanup refused"}
				}
				if !write(response) {
					return
				}
				if fulfilled != nil && !protocolErr {
					f.mu.Lock()
					ok := finishDocument(*fulfilled)
					if ok && f.popupOnFulfill == fulfilled.networkID {
						f.popupHeaders = msg.Params["responseHeaders"]
						ok = write(map[string]any{"method": "Page.windowOpen", "sessionId": msg.Session, "params": map[string]string{"url": "https://origin.example/forbidden"}})
					}
					f.mu.Unlock()
					if !ok {
						return
					}
				}
			}
			if authBurst > 0 {
				go func(count int) {
					for i := 0; i < count; i++ {
						if !write(map[string]any{"method": "Fetch.authRequired", "sessionId": sessionID, "params": map[string]any{"requestId": fmt.Sprintf("auth-burst-%d", i), "authChallenge": map[string]string{"source": "Proxy", "origin": "http://gateway.test:3128"}}}) {
							return
						}
						time.Sleep(time.Millisecond)
					}
				}(authBurst)
			}
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

// worker constructs a native controller against this fixture and bounds concurrent render
// admission.
func (f *nativeFixture) worker(t *testing.T) *NativeBrowser {
	t.Helper()
	w, err := NewNativeBrowser(NativeBrowserConfig{Endpoint: f.server.URL, BudgetEndpoint: f.server.URL, ProxyURL: "http://gateway.test:3128", ProxyToken: "sixteen-byte-token", NetworkIsolationVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestNativeBrowserConfigurationAndInitialReadiness(t *testing.T) {
	if _, err := NewNativeBrowser(NativeBrowserConfig{}); err == nil {
		t.Fatal("unverified network isolation accepted")
	}
	f := newNativeFixture(t)
	w := f.worker(t)
	if w.Ready() {
		t.Fatal("ready before capability probe")
	}
	if _, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{}); !errors.Is(err, ErrNativeNotReady) {
		t.Fatal(err)
	}
	for _, raw := range []string{"http://origin.example/", "https://origin.example:8443/", "https://127.0.0.1/"} {
		if _, err := w.Fetch(context.Background(), raw, NativeBrowserOptions{}); err == nil {
			t.Fatalf("unsupported native URL accepted: %s", raw)
		}
	}
}

// TestNativeLifecycleUsesScopedProxyAuth checks scoped proxy authentication, owned cleanup and
// preservation of the foreign sentinel.
func TestNativeLifecycleUsesScopedProxyAuth(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.authSource = "Proxy"
	f.authOrigin = "http://gateway.test:3128"
	f.mu.Unlock()
	got, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != "https://origin.example/final" || !strings.Contains(string(got.HTML), "Native browser fixture") || !w.Ready() {
		t.Fatalf("invalid native result: %+v ready=%v", got, w.Ready())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.proxyAuth["username"] != "extractor" || f.proxyAuth["password"] == "sixteen-byte-token" || len(fmt.Sprint(f.proxyAuth["password"])) != 64 {
		t.Fatal("proxy credentials not provided")
	}
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("owned resources leaked or foreign target harmed: %v %v", f.contexts, f.targets)
	}
}

func TestNativeSlowContextReceiptCompletesOwnedCleanup(t *testing.T) {
	f := newNativeFixture(t)
	f.contextsDelay = 2100 * time.Millisecond
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatalf("slow cleanup receipt tainted healthy worker: %v", err)
	}
	if !w.Ready() {
		t.Fatal("worker not ready after confirmed cleanup")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("owned cleanup not confirmed: %v %v", f.contexts, f.targets)
	}
	if len(f.methods) == 0 || f.methods[len(f.methods)-1] != "Target.getTargets" {
		t.Fatalf("cleanup did not complete target verification: %v", f.methods)
	}
}

// TestNativeSlowBrowserCleanupLeavesIndependentRevokeBudget exercises confirmed
// browser cleanup near its deadline without weakening either cleanup receipt.
func TestNativeSlowBrowserCleanupLeavesIndependentRevokeBudget(t *testing.T) {
	for _, invalidBrowserReceipt := range []bool{false, true} {
		t.Run(fmt.Sprint(invalidBrowserReceipt), func(t *testing.T) {
			f := newNativeFixture(t)
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.contextsDelay = 4500 * time.Millisecond
			f.failTargetReceipt = invalidBrowserReceipt
			f.mu.Unlock()
			f.budgetMu.Lock()
			f.budgetRevokeDelay = 800 * time.Millisecond
			f.budgetMu.Unlock()
			doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			if invalidBrowserReceipt {
				if !errors.Is(err, ErrNativeOwnershipLost) || len(doc.HTML) != 0 || w.Ready() {
					t.Fatal("unconfirmed browser cleanup escaped ownership fencing")
				}
			} else if err != nil || doc.StatusCode != 200 || !w.Ready() {
				t.Fatalf("confirmed browser cleanup consumed revoke deadline: %v", err)
			}
			f.budgetMu.Lock()
			defer f.budgetMu.Unlock()
			for _, receipt := range f.budgetReceipts {
				if !receipt.Revoked {
					t.Fatal("budget was not revoked")
				}
			}
		})
	}
}

func TestNativeStopLoadingFailureDoesNotInvalidateConfirmedCleanup(t *testing.T) {
	f := newNativeFixture(t)
	f.failStopLoading = true
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatalf("probe failed despite confirmed cleanup: %v", err)
	}
	if _, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{}); err != nil {
		t.Fatalf("fetch failed despite confirmed cleanup: %v", err)
	}
	if !w.Ready() {
		t.Fatal("confirmed cleanup tainted worker")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("owned resources remain or foreign target was removed: %v %v", f.contexts, f.targets)
	}
}

func TestNativeContextReceiptFailureTaintsWorker(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failContextReceipt = true
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeOwnershipLost) || w.Ready() {
		t.Fatalf("unconfirmed ownership remained ready: %v", err)
	}
}

func TestNativeTargetReceiptFailureTaintsWorker(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failTargetReceipt = true
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeOwnershipLost) || w.Ready() {
		t.Fatalf("unconfirmed target receipt remained ready: %v", err)
	}
}

func TestNativeEventOverflowTaintsEvenAfterOwnedCleanup(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.overflowAfterRequestBudget = true
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrBrowserEventOverflow) || !errors.Is(err, ErrNativeOwnershipLost) || w.Ready() {
		t.Fatalf("native overload did not fail and taint generation: %v ready=%v", err, w.Ready())
	}
	if fatal, ok := <-w.Fatal(); !ok || !errors.Is(fatal, ErrNativeWorkerFatal) {
		t.Fatalf("event overflow did not trigger fatal lifecycle: %v open=%v", fatal, ok)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("owned cleanup leaked or changed a foreign target: %v %v", f.contexts, f.targets)
	}
}

func TestNativePausedRequestDrainsEventsWhileRPCIsPending(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.requestBurst = 1
	f.pauseEventFlood = 300
	f.pauseEventInterval = time.Millisecond
	f.continueDelay = 100 * time.Millisecond
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if err != nil || !w.Ready() {
		t.Fatalf("asynchronous request decision filled the event queue: %v ready=%v", err, w.Ready())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("async request processing leaked owned resources or changed foreign target: %v %v", f.contexts, f.targets)
	}
}

func TestNativeEventRPCAdmissionIsBoundedAndResourceLimitIsRecoverable(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.pausedBurst = nativeEventRPCMaxInFlight + 1
	f.continueDelay = 100 * time.Millisecond
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, extractor.ErrWireLimit) || NativeResourceLimitReason(err) != "event_rpc_admission" || errors.Is(err, context.Canceled) || !w.Ready() {
		t.Fatalf("RPC cap did not fail as a recoverable resource limit: %v ready=%v", err, w.Ready())
	}
	f.mu.Lock()
	f.continueDelay = 0
	f.mu.Unlock()
	if _, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{}); err != nil || !w.Ready() {
		t.Fatalf("ordinary request failed after RPC admission limit: %v ready=%v", err, w.Ready())
	}
}

func TestNativeRPCAdmissionPreservesConcurrentPolicyAndAuthCauses(t *testing.T) {
	for _, tc := range []struct {
		name         string
		policy, auth bool
	}{
		{name: "policy", policy: true},
		{name: "auth", auth: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeFixture(t)
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.pausedBurst = nativeEventRPCMaxInFlight + 1
			f.continueDelay = 150 * time.Millisecond
			if tc.policy {
				f.policyEventAt = nativeEventRPCMaxInFlight + 1
			}
			if tc.auth {
				f.authEventAt = nativeEventRPCMaxInFlight + 1
			}
			f.mu.Unlock()
			_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			if !errors.Is(err, extractor.ErrWireLimit) || NativeResourceLimitReason(err) != "event_rpc_admission" {
				t.Fatalf("concurrent resource limit lost: %v reason=%q", err, NativeResourceLimitReason(err))
			}
			if tc.policy && !errors.Is(err, ErrUnsafePublicURL) {
				t.Fatalf("request policy cause was lost behind RPC cap: %v", err)
			}
			if tc.auth {
				var status *PublicHTTPStatusError
				if !errors.As(err, &status) || status.StatusCode != 401 {
					t.Fatalf("origin auth cause was lost behind RPC cap: %v", err)
				}
			}
		})
	}
}

func TestNativeWireBudgetCancellationDuringResponseFulfillmentKeepsWorkerReady(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.responsePolicy = true
	f.stallResponse = true
	f.exhaustBudgetOnFulfill = true
	f.mu.Unlock()

	got, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{BrowserOptions: BrowserOptions{Timeout: 4 * time.Second}})
	if NativeResourceLimitReason(err) != "wire_bytes" || errors.Is(err, ErrNativeOwnershipLost) || len(got.HTML) != 0 || !w.Ready() {
		t.Fatalf("exhausted render: error=%v reason=%q bytes=%d worker ready=%t", err, NativeResourceLimitReason(err), len(got.HTML), w.Ready())
	}

	f.mu.Lock()
	f.responsePolicy = false
	f.stallResponse = false
	f.exhaustBudgetOnFulfill = false
	f.mu.Unlock()
	got, err = w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{BrowserOptions: BrowserOptions{Timeout: 4 * time.Second}})
	if err != nil || len(got.HTML) == 0 || !w.Ready() {
		t.Fatalf("fresh render: error=%v bytes=%d worker ready=%t", err, len(got.HTML), w.Ready())
	}
}

func TestNativeWireAndFrameLimitsHaveFiniteReasons(t *testing.T) {
	t.Run("wire bytes", func(t *testing.T) {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.largeWireEvent = true
		f.mu.Unlock()
		_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		if !errors.Is(err, extractor.ErrWireLimit) || NativeResourceLimitReason(err) != "wire_bytes" {
			t.Fatalf("wire byte limit reason missing: %v reason=%q", err, NativeResourceLimitReason(err))
		}
	})
	t.Run("frame count", func(t *testing.T) {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.frameBurst = 129
		f.mu.Unlock()
		_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		if !errors.Is(err, extractor.ErrWireLimit) || NativeResourceLimitReason(err) != "frame_count" {
			t.Fatalf("frame count limit reason missing: %v reason=%q", err, NativeResourceLimitReason(err))
		}
	})
	t.Run("auth event count", func(t *testing.T) {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.authEventBurst = 257
		f.mu.Unlock()
		_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		if !errors.Is(err, extractor.ErrWireLimit) || NativeResourceLimitReason(err) != "auth_event_count" {
			t.Fatalf("auth event limit reason missing: %v reason=%q", err, NativeResourceLimitReason(err))
		}
	})
}

func TestNativeDOMLimitPreservesPendingPolicyAndAuthCauses(t *testing.T) {
	for _, tc := range []struct {
		name         string
		policy, auth bool
	}{
		{name: "policy", policy: true},
		{name: "auth", auth: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeFixture(t)
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.runtimePausedBurst = 1
			f.largeDOM = true
			if tc.policy {
				f.policyEventAt = 1
				f.policyRPCDelay = 150 * time.Millisecond
			}
			if tc.auth {
				f.authEventAt = 1
				f.authRPCDelay = 150 * time.Millisecond
			}
			f.mu.Unlock()
			_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{BrowserOptions: BrowserOptions{MaxDOMBytes: 32}})
			if !errors.Is(err, extractor.ErrOutputLimit) || NativeResourceLimitReason(err) != "dom_output" {
				t.Fatalf("DOM resource failure was lost: %v reason=%q", err, NativeResourceLimitReason(err))
			}
			if tc.policy && !errors.Is(err, ErrUnsafePublicURL) {
				t.Fatalf("pending request policy denial was lost: %v", err)
			}
			if tc.auth {
				var status *PublicHTTPStatusError
				if !errors.As(err, &status) || status.StatusCode != 401 {
					t.Fatalf("pending origin auth denial was lost: %v", err)
				}
			}
		})
	}
}

func TestNativeAsyncRequestRPCErrorStopsFetch(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.requestBurst = 1
	f.failContinueRequest = true
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	var protocolErr *cdproto.Error
	if !errors.As(err, &protocolErr) || protocolErr.Code != -32000 || !w.Ready() {
		t.Fatalf("asynchronous CDP failure was lost or tainted worker: %v ready=%v", err, w.Ready())
	}
}

func TestNativeDeniedPausedRequestIsNeverContinued(t *testing.T) {
	f := newNativeFixture(t)
	f.requestURL = "http://127.0.0.1/denied"
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.requestBurst = 1
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrUnsafePublicURL) || !w.Ready() {
		t.Fatalf("denied request did not fail with policy error: %v ready=%v", err, w.Ready())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	failed, continued := false, false
	for _, method := range f.methods {
		failed = failed || method == "Fetch.failRequest"
		continued = continued || method == "Fetch.continueRequest"
	}
	if !failed || continued {
		t.Fatalf("denied request decision failed=%v continued=%v methods=%v", failed, continued, f.methods)
	}
}

func TestNativeTerminalRequestDecisionStillProcessesOwnershipEvents(t *testing.T) {
	f := newNativeFixture(t)
	f.requestURL = "http://127.0.0.1/denied"
	f.detachAfterPaused = true
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.requestBurst = 1
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeOwnershipLost) || w.Ready() {
		t.Fatalf("ownership loss was ignored while denied request was settling: %v ready=%v", err, w.Ready())
	}
}

func TestNativeDetachedTargetUsesDetachedSessionNotEnvelope(t *testing.T) {
	tests := []struct {
		name, envelope, detached string
		malformed                bool
		wantErr                  error
		wantReady                bool
		wantOwnershipError       bool
	}{
		{name: "child detach delivered on owned envelope", envelope: "owned-session", detached: "child-session", wantReady: true},
		{name: "root scoped owned detach", envelope: "", detached: "owned-session", wantErr: ErrNativeOwnershipLost, wantOwnershipError: true},
		{name: "owned envelope owned detach", envelope: "owned-session", detached: "owned-session", wantErr: ErrNativeOwnershipLost, wantOwnershipError: true},
		{name: "foreign envelope cannot claim owned detach", envelope: "foreign-session", detached: "owned-session", wantReady: true},
		{name: "malformed root detach fails closed", envelope: "", malformed: true,
			wantErr: ErrNativePolicy, wantOwnershipError: true},
		{name: "malformed owned-envelope detach fails closed", envelope: "owned-session", malformed: true,
			wantErr: ErrNativePolicy, wantOwnershipError: true},
		{name: "malformed foreign-envelope detach ignored", envelope: "foreign-session", malformed: true, wantReady: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newNativeFixture(t)
			f.mu.Lock()
			f.requestBurst = 1
			f.detachAfterPaused = true
			f.detachOverride = true
			f.detachEnvelope = test.envelope
			f.detachSession = test.detached
			f.detachMalformed = test.malformed
			f.mu.Unlock()
			w := f.worker(t)
			var diagnostics [][2]string
			w.cfg.Diagnostic = func(stage, reason string) {
				diagnostics = append(diagnostics, [2]string{stage, reason})
			}
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			if test.wantErr != nil && !errors.Is(err, test.wantErr) {
				t.Fatalf("Fetch error = %v, want %v", err, test.wantErr)
			}
			if test.wantErr == nil && err != nil {
				t.Fatalf("Fetch failed for unrelated detach: %v", err)
			}
			if w.Ready() != test.wantReady {
				t.Fatalf("Ready() = %v, want %v", w.Ready(), test.wantReady)
			}
			if test.wantOwnershipError && !errors.Is(err, ErrNativeOwnershipLost) {
				t.Fatalf("ambiguous/owned detach did not taint the generation: %v", err)
			}
			if test.wantErr == nil && len(doc.HTML) == 0 {
				t.Fatal("successful child/foreign detach should preserve the document")
			}
			if test.wantErr != nil && len(doc.HTML) != 0 {
				t.Fatalf("document escaped after detach failure: %d bytes", len(doc.HTML))
			}
			if test.wantOwnershipError {
				if fatal, ok := <-w.Fatal(); !ok || !errors.Is(fatal, ErrNativeWorkerFatal) {
					t.Fatalf("permanent detach did not trigger fatal lifecycle: %v open=%v", fatal, ok)
				}
				wantReason := "owned_detach"
				if test.malformed {
					wantReason = "malformed_detach"
				}
				if len(diagnostics) != 1 || diagnostics[0] != [2]string{"events", wantReason} {
					t.Fatalf("unexpected finite detach diagnostic: %v", diagnostics)
				}
				f.mu.Lock()
				methodsAfterFailure := len(f.methods)
				f.mu.Unlock()
				if _, nextErr := w.Fetch(context.Background(), "https://origin.example/next", NativeBrowserOptions{}); !errors.Is(nextErr, ErrNativeOwnershipLost) {
					t.Fatalf("tainted browser accepted a later fetch: %v", nextErr)
				}
				f.mu.Lock()
				defer f.mu.Unlock()
				if len(f.methods) != methodsAfterFailure {
					t.Fatalf("tainted browser allocated resources on a later fetch: before=%d after=%d methods=%v",
						methodsAfterFailure, len(f.methods), f.methods)
				}
			}
		})
	}
}

func TestNativeCleanupOverflowClearsCompletedHTML(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.cleanupEventFlood = 1024
	f.mu.Unlock()
	doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrBrowserEventOverflow) || !errors.Is(err, ErrNativeOwnershipLost) || w.Ready() {
		t.Fatalf("cleanup overload was not surfaced and tainted: %v ready=%v", err, w.Ready())
	}
	if len(doc.HTML) != 0 {
		t.Fatalf("HTML escaped after cleanup overload: %d bytes", len(doc.HTML))
	}
}

func TestNativePageMonitorMinimumSettleCapturesLateArticle(t *testing.T) {
	f := newNativeFixture(t)
	f.lateAppendAfter = 1400 * time.Millisecond
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{BrowserOptions: BrowserOptions{MinSettle: 2 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(started) < 2*time.Second {
		t.Fatalf("minimum settle returned too early: %v", time.Since(started))
	}
	if !strings.Contains(string(doc.HTML), "Late second post.") {
		t.Fatalf("late post lost: %s", doc.HTML)
	}
}

func TestNativeNeverSendsProxySecretToOriginOrOtherProxy(t *testing.T) {
	for _, tc := range []struct{ source, origin string }{{"Server", "https://origin.example"}, {"Proxy", "http://other-gateway.test:3128"}} {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.authSource = tc.source
		f.authOrigin = tc.origin
		f.mu.Unlock()
		_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		var status *PublicHTTPStatusError
		if !errors.As(err, &status) {
			t.Fatalf("auth challenge not rejected: %v", err)
		}
		f.mu.Lock()
		if f.proxyAuth["response"] != "CancelAuth" || f.proxyAuth["password"] != nil {
			t.Error("proxy secret leaked to unauthorized challenge")
		}
		f.mu.Unlock()
	}
}

func TestNativeRateLimitAndCancellationCleanup(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.status = 429
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	var status *PublicHTTPStatusError
	if !errors.As(err, &status) || status.StatusCode != 429 || status.RetryAfterSeconds == nil || *status.RetryAfterSeconds != 30 {
		t.Fatalf("rate-limit metadata lost: %v", err)
	}
	f.mu.Lock()
	f.status = 200
	f.empty = true
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = w.Fetch(ctx, "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, context.DeadlineExceeded) || !w.Ready() {
		f.mu.Lock()
		methods := append([]string(nil), f.methods...)
		contexts := len(f.contexts)
		targets := len(f.targets)
		f.mu.Unlock()
		t.Fatalf("cancel cleanup failed: %v ready=%v methods=%v contexts=%d targets=%d", err, w.Ready(), methods, contexts, targets)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 {
		t.Fatalf("cancel leaked owned resources: %v %v", f.contexts, f.targets)
	}
}

func TestNativeOwnershipLossPermanentlyDisablesGeneration(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failCleanup = true
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeOwnershipLost) || w.Ready() {
		t.Fatalf("unconfirmed ownership remained ready: %v", err)
	}
	if err := w.Probe(context.Background()); !errors.Is(err, ErrNativeOwnershipLost) {
		t.Fatalf("tainted worker retried: %v", err)
	}
}

func TestNativeBrowserPinnedCloakProbe(t *testing.T) {
	endpoint := os.Getenv("GO_NATIVE_BROWSER_TEST_ENDPOINT")
	if endpoint == "" {
		if os.Getenv("GO_NATIVE_BROWSER_TEST_REQUIRED") == "1" {
			t.Fatal("GO_NATIVE_BROWSER_TEST_ENDPOINT required")
		}
		t.Skip("set dedicated pinned Cloak endpoint for native capability probe")
	}
	proxy := os.Getenv("GO_NATIVE_BROWSER_TEST_PROXY")
	if proxy == "" {
		proxy = "http://127.0.0.1:9"
	}
	token := os.Getenv("GO_NATIVE_BROWSER_TEST_PROXY_TOKEN")
	if token == "" {
		token = "probe-only-token-16"
	}
	w, err := NewNativeBrowser(NativeBrowserConfig{Endpoint: endpoint, ProxyURL: proxy, ProxyToken: token, NetworkIsolationVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err = w.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	if !w.Ready() {
		t.Fatal("probe did not establish readiness")
	}
	if err = w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if w.Ready() {
		t.Fatal("closed native worker ready")
	}
	if w.CheckReady(context.Background()) {
		t.Fatal("closed native worker recovered readiness")
	}
}

// TestNativeBrowserLivePopups requires GO_NATIVE_BROWSER_TEST_POPUPS=1 and
// GO_BROWSER_TEST_ENDPOINT pointing to a dedicated offline Chromium with
// --disable-popup-blocking and the Go httptest certificate pinned via
// --ignore-certificate-errors-spki-list=OJ+e3lINvDPSrrxIkkatieIh0ewV9pPDSMWLCCGTZ6o=
// Use a disposable profile. The fixture never forwards to external hosts.
func TestNativeBrowserLivePopups(t *testing.T) {
	if os.Getenv("GO_NATIVE_BROWSER_TEST_POPUPS") != "1" {
		t.Skip("requires dedicated offline Chromium with the httptest certificate pinned")
	}
	endpoint := browserTestEndpoint(t)
	u, err := url.Parse(endpoint)
	if err != nil || validateLoopbackURL(u) != nil {
		t.Fatal("popup tests require a loopback HTTP debugger")
	}
	// noopener allows popup navigation to race the Page.windowOpen handler.
	const openPopup = "window.open('/popup', '_blank', 'noopener')"
	for _, tc := range []struct{ name, frame, action string }{
		{"positive-control", "", openPopup},
		{"main", "", openPopup},
		{"child", "/child", openPopup},
		{"cross-origin", "https://frame.test/child", openPopup},
		{"link", "", "document.querySelector('a').click()"},
		{"form", "", "document.querySelector('form').submit()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var executed, restricted, popups atomic.Int32
			popupSeen := make(chan struct{})
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/popup":
					if popups.Add(1) == 1 {
						close(popupSeen)
					}
					w.WriteHeader(http.StatusNoContent)
				case "/executed":
					executed.Add(1)
					if r.URL.Query().Get("domain") == "SecurityError" {
						restricted.Add(1)
					}
					w.WriteHeader(http.StatusNoContent)
				case "/", "/child":
					w.Header().Set("Content-Type", "text/html")
					if r.URL.Path == "/" && tc.frame != "" {
						fmt.Fprintf(w, `<!doctype html><body>Parent<iframe src="%s"></iframe>`, tc.frame)
						return
					}
					fmt.Fprintf(w, `<!doctype html><body>Opener
<a href="/popup" target="_blank">Link</a><form action="/popup" target="_blank"></form>
<script>
let domain = "allowed";
try { document.domain = location.hostname } catch (e) { domain = e.name }
fetch("/executed?domain=" + domain).then(() => { %s; });
</script>`, tc.action)
				default:
					http.NotFound(w, r)
				}
			}))
			defer origin.Close()
			proxy, drain := nativePopupProxy(t, origin.Listener.Addr().String())
			defer drain()
			worker, err := NewNativeBrowser(NativeBrowserConfig{
				Endpoint: endpoint, ProxyURL: proxy.URL, ProxyToken: "sixteen-byte-token", NetworkIsolationVerified: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			defer worker.Close(ctx)
			if err := worker.Probe(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.name == "positive-control" {
				// Use the same isolated proxy and opener without installing Fetch guards.
				res, err := worker.openCDP(ctx)
				if err != nil {
					t.Fatal(err)
				}
				err = res.client.call(ctx, res.sessionID, "Page.navigate", map[string]any{"url": "https://opener.test/"}, nil)
				if err == nil {
					select {
					case <-popupSeen:
					case <-ctx.Done():
						err = ctx.Err()
					}
				}
				if err := errors.Join(err, res.cleanup()); err != nil {
					t.Fatal(err)
				}
				drain()
				origin.Close()
				t.Logf("control executed=%d popup_requests=%d", executed.Load(), popups.Load())
				if executed.Load() != 1 || popups.Load() != 1 {
					t.Fatal("expected one unguarded opener and one popup request")
				}
				return
			}
			doc, err := worker.Fetch(ctx, "https://opener.test/", NativeBrowserOptions{})
			drain()
			origin.Close()
			t.Logf("executed=%d domain_restricted=%d popup_requests=%d", executed.Load(), restricted.Load(), popups.Load())
			if executed.Load() != 1 || restricted.Load() != 1 || popups.Load() != 0 {
				t.Error("expected one sandboxed opener and zero popup requests")
			}
			if !errors.Is(err, ErrNativeUnsupported) || nativeEventReason(err) != "popup_denied" || len(doc.HTML) != 0 || !worker.Ready() {
				t.Fatalf("unexpected popup outcome: reason=%q err=%v", nativeEventReason(err), err)
			}
		})
	}
}

// nativePopupProxy terminates budget requests and tunnels both synthetic
// origins to the same loopback listener without resolving the requested host.
func nativePopupProxy(t *testing.T, address string) (*httptest.Server, func()) {
	var budget nativeFixture
	var tunnels sync.WaitGroup
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/render-budgets") {
			budget.serveBudget(w, r)
			return
		}
		if r.Method != http.MethodConnect || (r.Host != "opener.test:443" && r.Host != "frame.test:443") {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		upstream, err := dialLoopback(r.Context(), "tcp", address)
		if err != nil {
			t.Error(err)
			return
		}
		// Server.Close stops tracking a connection as soon as it is hijacked.
		tunnels.Add(1)
		defer tunnels.Done()
		defer upstream.Close()
		client, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		deadline := time.Now().Add(10 * time.Second)
		client.SetDeadline(deadline)
		upstream.SetDeadline(deadline)
		io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		// Forward buffered bytes through EOF, then let the origin finish
		// processing the request even if Chromium has already disconnected.
		sent := make(chan error, 1)
		go func() {
			_, err := io.Copy(upstream, buffered.Reader)
			upstream.(*net.TCPConn).CloseWrite()
			sent <- err
		}()
		if _, err := io.Copy(client, upstream); err != nil {
			if _, err := io.Copy(io.Discard, upstream); err != nil {
				t.Errorf("popup origin did not drain: %v", err)
			}
		}
		if err := <-sent; err != nil {
			t.Errorf("popup tunnel did not drain: %v", err)
		}
	}))
	return proxy, sync.OnceFunc(func() {
		proxy.Close()
		tunnels.Wait()
	})
}

func TestNativeBrowserControlledOrigin(t *testing.T) {
	endpoint, proxy, raw := os.Getenv("GO_NATIVE_BROWSER_TEST_ENDPOINT"), os.Getenv("GO_NATIVE_BROWSER_TEST_PROXY"), os.Getenv("GO_NATIVE_BROWSER_TEST_URL")
	if endpoint == "" || proxy == "" || raw == "" {
		t.Skip("requires dedicated Cloak, isolated authenticated gateway and HTTPS fixture")
	}
	w, err := NewNativeBrowser(NativeBrowserConfig{Endpoint: endpoint, ProxyURL: proxy, ProxyToken: os.Getenv("GO_NATIVE_BROWSER_TEST_PROXY_TOKEN"), NetworkIsolationVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err = w.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := w.Fetch(ctx, raw, NativeBrowserOptions{ReadySelector: os.Getenv("GO_NATIVE_BROWSER_TEST_SELECTOR")})
	if err != nil {
		t.Fatal(err)
	}
	if got.StatusCode != 200 || len(got.HTML) == 0 || got.DOMBytes != len(got.HTML) {
		t.Fatalf("invalid controlled native result: %+v", got)
	}
	if anchor := os.Getenv("GO_NATIVE_BROWSER_TEST_ANCHOR"); anchor != "" && !strings.Contains(string(got.HTML), anchor) {
		t.Fatalf("controlled fixture did not reach expected rendered state")
	}
	if !w.Ready() {
		t.Fatal("cleaned successful job lost readiness")
	}
}

func TestNativeDOMByteLimitRechecksScalarReply(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{BrowserOptions: BrowserOptions{MaxDOMBytes: 32}})
	if !errors.Is(err, extractor.ErrOutputLimit) || NativeResourceLimitReason(err) != "dom_output" || !w.Ready() {
		t.Fatalf("DOM guard or cleanup failed: %v", err)
	}
}

func TestNativeDisconnectLosesReadinessWithoutReplay(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	var diagnostics [][2]string
	w.cfg.Diagnostic = func(stage, reason string) {
		diagnostics = append(diagnostics, [2]string{stage, reason})
	}
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.disconnect = true
	f.mu.Unlock()
	doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeOwnershipLost) || w.Ready() || len(doc.HTML) != 0 {
		t.Fatalf("lost connection remained ready: %v", err)
	}
	disconnected, transportFailure, cleanupFailure := false, false, false
	for _, diagnostic := range diagnostics {
		disconnected = disconnected || diagnostic == [2]string{"events", "client_disconnected"}
		transportFailure = transportFailure || diagnostic == [2]string{"events", "transport_error"} || diagnostic == [2]string{"dom", "transport_error"} || diagnostic == [2]string{"navigate", "transport_error"}
		cleanupFailure = cleanupFailure || diagnostic == [2]string{"cleanup", "ownership_loss"}
	}
	// The event consumer or pending RPC can observe the socket closing first;
	// cleanup may then report the same lost connection as ownership loss.
	if !disconnected && !(transportFailure && cleanupFailure) {
		t.Fatalf("unexpected finite disconnect diagnostic: %v", diagnostics)
	}
	f.mu.Lock()
	methods := len(f.methods)
	f.mu.Unlock()
	if _, err := w.Fetch(context.Background(), "https://origin.example/next", NativeBrowserOptions{}); !errors.Is(err, ErrNativeOwnershipLost) {
		t.Fatalf("disconnected generation accepted another job: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.methods) != methods {
		t.Fatal("disconnected generation allocated resources on the next job")
	}
}

func TestNativeTargetCrashRecoversOnlyAfterOwnedCleanupAndBrowserHealthCheck(t *testing.T) {
	f := newNativeFixture(t)
	f.mu.Lock()
	f.targetCrashed = true
	f.mu.Unlock()
	w := f.worker(t)
	var diagnostics [][2]string
	w.cfg.Diagnostic = func(stage, reason string) {
		diagnostics = append(diagnostics, [2]string{stage, reason})
	}
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeTargetCrashed) || errors.Is(err, ErrNativeOwnershipLost) || len(doc.HTML) != 0 || !w.Ready() {
		t.Fatalf("owned target crash did not recover for the next job: err=%v ready=%v", err, w.Ready())
	}
	if len(diagnostics) != 1 || diagnostics[0] != [2]string{"events", "target_crashed"} {
		t.Fatalf("unexpected finite crash diagnostic: %v", diagnostics)
	}
	if _, err := w.Fetch(context.Background(), "https://origin.example/next", NativeBrowserOptions{}); err != nil || !w.Ready() {
		t.Fatalf("next independent job failed after recovered crash: %v ready=%v", err, w.Ready())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("crash recovery leaked owned resources or changed a foreign target: %v %v", f.contexts, f.targets)
	}
}

func TestNativeTargetCrashSkipsUnresponsivePageStopButDisposesContext(t *testing.T) {
	f := newNativeFixture(t)
	f.mu.Lock()
	f.targetCrashed = true
	f.mu.Unlock()
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.hangStopLoading = true
	stopsBefore := 0
	for _, method := range f.methods {
		if method == "Page.stopLoading" {
			stopsBefore++
		}
	}
	f.mu.Unlock()
	started := time.Now()
	doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeTargetCrashed) || errors.Is(err, ErrNativeOwnershipLost) || len(doc.HTML) != 0 || !w.Ready() {
		t.Fatalf("crashed page stop prevented safe context cleanup: err=%v ready=%v", err, w.Ready())
	}
	if time.Since(started) > time.Second {
		t.Fatal("crashed renderer consumed the cleanup deadline before disposal")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	stopsAfter, disposals := 0, 0
	for _, method := range f.methods {
		if method == "Page.stopLoading" {
			stopsAfter++
		}
		if method == "Target.disposeBrowserContext" {
			disposals++
		}
	}
	if stopsAfter != stopsBefore || disposals != 2 || len(f.contexts) != 0 || len(f.targets) != 1 {
		t.Fatalf("crash cleanup did not dispose only owned context: stops=%d/%d disposals=%d contexts=%v targets=%v", stopsBefore, stopsAfter, disposals, f.contexts, f.targets)
	}
}

func TestNativeTargetCrashRequiresCleanReceiptsAndSameGeneration(t *testing.T) {
	for _, mode := range []string{"cleanup", "context_receipt", "target_receipt", "generation", "discovery", "disconnected", "owned_detach"} {
		t.Run(mode, func(t *testing.T) {
			f := newNativeFixture(t)
			f.mu.Lock()
			f.targetCrashed = true
			f.mu.Unlock()
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			switch mode {
			case "cleanup":
				f.failCleanup = true
			case "context_receipt":
				f.failContextReceipt = true
			case "target_receipt":
				f.failTargetReceipt = true
			case "generation":
				f.changeGenerationOnCrash = true
			case "disconnected":
				f.disconnectOnCrash = true
			case "discovery":
				f.unavailableOnCrash = true
			case "owned_detach":
				f.detachOnCrash = true
			}
			f.mu.Unlock()
			doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			if !errors.Is(err, ErrNativeTargetCrashed) || !errors.Is(err, ErrNativeOwnershipLost) || len(doc.HTML) != 0 || w.Ready() {
				t.Fatalf("unsafe crash recovery for %s: err=%v ready=%v", mode, err, w.Ready())
			}
			if _, err := w.Fetch(context.Background(), "https://origin.example/next", NativeBrowserOptions{}); !errors.Is(err, ErrNativeOwnershipLost) {
				t.Fatalf("terminal crash state allowed another job: %v", err)
			}
		})
	}
}

func TestNativeForeignTargetCrashDoesNotTaintOwnedWorker(t *testing.T) {
	f := newNativeFixture(t)
	f.mu.Lock()
	f.targetCrashed = true
	f.foreignTargetCrash = true
	f.mu.Unlock()
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if err != nil || len(doc.HTML) == 0 || !w.Ready() {
		t.Fatalf("foreign crash affected owned page: err=%v ready=%v", err, w.Ready())
	}
}

func TestNativeTargetCrashCannotRestoreReadinessAfterClose(t *testing.T) {
	f := newNativeFixture(t)
	f.mu.Lock()
	f.targetCrashed = true
	f.mu.Unlock()
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	crashSeen := make(chan struct{}, 1)
	w.cfg.Diagnostic = func(stage, reason string) {
		if stage == "events" && reason == "target_crashed" {
			select {
			case crashSeen <- struct{}{}:
			default:
			}
		}
	}
	f.mu.Lock()
	f.contextsDelay = 100 * time.Millisecond
	f.mu.Unlock()
	type fetchResult struct {
		doc RenderedDocument
		err error
	}
	fetched := make(chan fetchResult, 1)
	go func() {
		doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		fetched <- fetchResult{doc: doc, err: err}
	}()
	select {
	case <-crashSeen:
	case <-time.After(time.Second):
		t.Fatal("owned target crash was not observed")
	}
	closed := make(chan error, 1)
	go func() { closed <- w.Close(context.Background()) }()
	select {
	case result := <-fetched:
		if result.err == nil || len(result.doc.HTML) != 0 || w.Ready() {
			t.Fatalf("close race restored readiness or returned content: err=%v ready=%v", result.err, w.Ready())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fetch did not finish during close")
	}
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("close failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("close did not join the active fetch")
	}
}

func TestNativeTargetCrashCombinedWithEventOverflowStaysTerminal(t *testing.T) {
	f := newNativeFixture(t)
	f.mu.Lock()
	f.targetCrashed = true
	f.mu.Unlock()
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.cleanupEventFlood = 1024
	f.mu.Unlock()
	doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeTargetCrashed) || !errors.Is(err, ErrBrowserEventOverflow) || !errors.Is(err, ErrNativeOwnershipLost) || len(doc.HTML) != 0 || w.Ready() {
		t.Fatalf("crash plus overflow did not remain terminal: err=%v ready=%v", err, w.Ready())
	}
}

func TestNativeCrashRecoveryRejectsMixedLateRPCFailures(t *testing.T) {
	lateRPC := errors.New("late protocol failure")
	for _, tc := range []struct {
		name       string
		err        error
		connected  bool
		cleanupErr error
		want       bool
	}{
		{name: "pure crash", err: ErrNativeTargetCrashed, connected: true, want: true},
		{name: "late rpc error", err: errors.Join(ErrNativeTargetCrashed, lateRPC), connected: true},
		{name: "ownership failure", err: errors.Join(ErrNativeTargetCrashed, ErrNativeOwnershipLost), connected: true},
		{name: "event overflow", err: errors.Join(ErrNativeTargetCrashed, ErrBrowserEventOverflow), connected: true},
		{name: "disconnected cdp", err: ErrNativeTargetCrashed},
		{name: "cleanup failure", err: ErrNativeTargetCrashed, connected: true, cleanupErr: ErrNativeOwnershipLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nativeCrashRecoveryAllowed(true, tc.err, tc.connected, tc.cleanupErr); got != tc.want {
				t.Fatalf("recovery eligibility = %v, want %v", got, tc.want)
			}
		})
	}
	if !nativeCrashCancellation(context.Canceled, ErrNativeTargetCrashed, true) {
		t.Fatal("expected cancellation caused by the owned crash was treated as a late RPC failure")
	}
	if nativeCrashCancellation(lateRPC, ErrNativeTargetCrashed, true) ||
		nativeCrashCancellation(errors.Join(context.Canceled, lateRPC), ErrNativeTargetCrashed, true) ||
		nativeCrashCancellation(context.Canceled, context.Canceled, true) {
		t.Fatal("substantive or unrelated RPC failure was hidden")
	}
}

func TestNativeLostCreateReceiptRequiresSupervisorRecovery(t *testing.T) {
	f := newNativeFixture(t)
	f.mu.Lock()
	f.dropReply = true
	f.mu.Unlock()
	w := f.worker(t)
	if err := w.Probe(context.Background()); !errors.Is(err, ErrNativeOwnershipLost) || w.Ready() {
		t.Fatalf("unknown created context was treated as clean: %v", err)
	}
	if w.CheckReady(context.Background()) {
		t.Fatal("worker with an unconfirmed cleanup receipt recovered readiness")
	}
	if err := w.Probe(context.Background()); !errors.Is(err, ErrNativeOwnershipLost) {
		t.Fatalf("lost ownership retried: %v", err)
	}
}

func TestNativeBusyAndCloseDrainOwnedJob(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.empty = true
	f.mu.Unlock()
	finished := make(chan error, 1)
	go func() {
		_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		finished <- err
	}()
	select {
	case <-f.navigated:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not navigate")
	}
	waitCtx, cancelWait := context.WithCancel(context.Background())
	defer cancelWait()
	queued := make(chan error, 1)
	go func() {
		_, err := w.Fetch(waitCtx, "https://origin.example/second", NativeBrowserOptions{})
		queued <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatalf("drain did not cancel owned job: %v", err)
	}
	if err := <-queued; !errors.Is(err, ErrNativeNotReady) {
		t.Fatalf("queued operation did not stop on close: %v", err)
	}
	if w.Ready() {
		t.Fatal("drained worker ready")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("drain did not clean only owned resources: %v %v", f.contexts, f.targets)
	}
}

// TestNativeBrowserConcurrentRendersUseIndependentTargets keeps overlapping renders in distinct
// contexts without sharing target state.
func TestNativeBrowserConcurrentRendersUseIndependentTargets(t *testing.T) {
	f := newNativeFixture(t)
	w, err := NewNativeBrowser(NativeBrowserConfig{Endpoint: f.server.URL, BudgetEndpoint: f.server.URL, ProxyURL: "http://gateway.test:3128", ProxyToken: "sixteen-byte-token", NetworkIsolationVerified: true, MaxConcurrent: 2, MaxWaiters: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.navigateDelay = 150 * time.Millisecond
	f.mu.Unlock()
	results := make(chan error, 3)
	for _, raw := range []string{"https://origin.example/one", "https://origin.example/two"} {
		go func(raw string) {
			_, err := w.Fetch(context.Background(), raw, NativeBrowserOptions{BrowserOptions: BrowserOptions{Timeout: 3 * time.Second}})
			results <- err
		}(raw)
	}
	for range 2 {
		select {
		case <-f.navigateStarts:
		case <-time.After(time.Second):
			t.Fatal("two render operations did not reach navigation concurrently")
		}
	}
	if len(w.slots) != 2 {
		t.Fatalf("native render slots active=%d, want 2", len(w.slots))
	}
	go func() {
		_, err := w.Fetch(context.Background(), "https://origin.example/three", NativeBrowserOptions{BrowserOptions: BrowserOptions{Timeout: 3 * time.Second}})
		results <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		w.mu.Lock()
		waiters := len(w.waiters)
		w.mu.Unlock()
		if waiters == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("third operation did not wait for native render admission")
		}
		time.Sleep(time.Millisecond)
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatalf("parallel render failed: %v", err)
		}
	}
	select {
	case <-f.navigateStarts:
	case <-time.After(time.Second):
		t.Fatal("third operation did not run after a slot became available")
	}
	if err := <-results; err != nil {
		t.Fatalf("queued third render failed: %v", err)
	}
	if !w.Ready() {
		t.Fatal("one operation tainted readiness after sibling success")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("parallel cleanup leaked or touched a foreign target: %v %v", f.contexts, f.targets)
	}
}

// TestNativeBrowserWaiterIsBoundedAndCancelable prevents queued work from exceeding admission
// capacity or surviving cancellation.
func TestNativeBrowserWaiterIsBoundedAndCancelable(t *testing.T) {
	f := newNativeFixture(t)
	w, err := NewNativeBrowser(NativeBrowserConfig{Endpoint: f.server.URL, BudgetEndpoint: f.server.URL, ProxyURL: "http://gateway.test:3128", ProxyToken: "sixteen-byte-token", NetworkIsolationVerified: true, MaxConcurrent: 1, MaxWaiters: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.navigateDelay = 250 * time.Millisecond
	f.mu.Unlock()
	active := make(chan error, 1)
	go func() {
		_, err := w.Fetch(context.Background(), "https://origin.example/active", NativeBrowserOptions{})
		active <- err
	}()
	select {
	case <-f.navigateStarts:
	case <-time.After(time.Second):
		t.Fatal("active render did not start")
	}
	waitCtx, cancelWait := context.WithCancel(context.Background())
	queued := make(chan error, 1)
	go func() {
		_, err := w.Fetch(waitCtx, "https://origin.example/queued", NativeBrowserOptions{})
		queued <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		w.mu.Lock()
		waiters := len(w.waiters)
		w.mu.Unlock()
		if waiters == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second operation did not enter bounded wait queue")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := w.Fetch(context.Background(), "https://origin.example/rejected", NativeBrowserOptions{}); !errors.Is(err, ErrNativeBusy) {
		t.Fatalf("waiter cap did not reject excess caller: %v", err)
	}
	cancelWait()
	if err := <-queued; !errors.Is(err, context.Canceled) {
		t.Fatalf("queued render ignored cancellation: %v", err)
	}
	if err := <-active; err != nil {
		t.Fatalf("active render was affected by sibling cancellation: %v", err)
	}
	if !w.Ready() {
		t.Fatal("canceling a waiter tainted the browser generation")
	}
}

// TestNativeBrowserAdmissionDeadlineDoesNotCreateTarget ensures timed-out admission never
// allocates browser resources.
func TestNativeBrowserAdmissionDeadlineDoesNotCreateTarget(t *testing.T) {
	f := newNativeFixture(t)
	w, err := NewNativeBrowser(NativeBrowserConfig{Endpoint: f.server.URL, BudgetEndpoint: f.server.URL, ProxyURL: "http://gateway.test:3128", ProxyToken: "sixteen-byte-token", NetworkIsolationVerified: true, MaxConcurrent: 1, MaxWaiters: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.navigateDelay = 200 * time.Millisecond
	f.mu.Unlock()
	active := make(chan error, 1)
	go func() {
		_, err := w.Fetch(context.Background(), "https://origin.example/active", NativeBrowserOptions{BrowserOptions: BrowserOptions{Timeout: time.Second}})
		active <- err
	}()
	select {
	case <-f.navigateStarts:
	case <-time.After(time.Second):
		t.Fatal("active render did not reach navigation")
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = w.Fetch(waitCtx, "https://origin.example/waiting", NativeBrowserOptions{BrowserOptions: BrowserOptions{Timeout: time.Second}})
	if !errors.Is(err, ErrNativeBusy) || !errors.Is(err, ErrNativeAdmissionDeadline) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("admission-only deadline was not retryable busy: %v", err)
	}
	if err := <-active; err != nil {
		t.Fatalf("active render was affected by sibling admission timeout: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	createContexts := 0
	for _, method := range f.methods {
		if method == "Target.createBrowserContext" {
			createContexts++
		}
	}
	if createContexts != 2 { // one startup probe and one actual render
		t.Fatalf("waiter created a browser context before admission: create contexts=%d methods=%v", createContexts, f.methods)
	}
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("admission timeout leaked a resource or changed a foreign target: %v %v", f.contexts, f.targets)
	}
}

// TestNativeBrowserGenerationTaintCancelsEveryActiveOperation fences all operations when the
// shared browser generation loses trust.
func TestNativeBrowserGenerationTaintCancelsEveryActiveOperation(t *testing.T) {
	f := newNativeFixture(t)
	w, err := NewNativeBrowser(NativeBrowserConfig{Endpoint: f.server.URL, BudgetEndpoint: f.server.URL, ProxyURL: "http://gateway.test:3128", ProxyToken: "sixteen-byte-token", NetworkIsolationVerified: true, MaxConcurrent: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.empty = true
	f.navigateDelay = time.Second
	f.contexts["foreign-context"] = true
	f.mu.Unlock()
	results := make(chan error, 3)
	for _, raw := range []string{"https://origin.example/one", "https://origin.example/two"} {
		go func(raw string) {
			_, err := w.Fetch(context.Background(), raw, NativeBrowserOptions{})
			results <- err
		}(raw)
	}
	for range 2 {
		select {
		case <-f.navigateStarts:
		case <-time.After(time.Second):
			t.Fatal("both operations did not become active")
		}
	}
	go func() {
		_, err := w.Fetch(context.Background(), "https://origin.example/waiting", NativeBrowserOptions{})
		results <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		w.mu.Lock()
		waiters := len(w.waiters)
		w.mu.Unlock()
		if waiters == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("waiting operation did not enter admission queue")
		}
		time.Sleep(time.Millisecond)
	}
	f.mu.Lock()
	f.contextsDelay = time.Second
	f.mu.Unlock()
	w.taint("events", "client_disconnected")
	select {
	case err := <-results:
		if !errors.Is(err, ErrNativeOwnershipLost) {
			t.Fatalf("admission waiter did not wake on generation loss: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("admission waiter remained blocked while active cleanup drained")
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-results:
			if err == nil {
				t.Fatal("generation loss did not cancel active render")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("active render did not drain after generation loss")
		}
	}
	if w.Ready() || len(w.operations) != 0 || len(w.slots) != 0 {
		t.Fatal("generation taint left active operations or slots")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 1 || !f.contexts["foreign-context"] || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("generation taint leaked owned resources or harmed foreign target: %v %v", f.contexts, f.targets)
	}
}

func TestNativeBrowserIgnoresSiblingSessionDetach(t *testing.T) {
	f := newNativeFixture(t)
	f.foreignDetachOnNavigate = true
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{}); err != nil || !w.Ready() {
		t.Fatalf("foreign session detach tainted owned render: err=%v ready=%v", err, w.Ready())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("sibling detach leaked resources or touched foreign target: %v %v", f.contexts, f.targets)
	}
}

func TestNativeBrowserDialRetriesOnlyInitialHandshake(t *testing.T) {
	var requests atomic.Int32
	var textCommands atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := requests.Add(1)
		if attempt <= 2 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack handshake %d: %v", attempt, err)
				return
			}
			_ = conn.Close()
			return
		}
		conn, _, _, err := ws.UpgradeHTTP(r, w)
		if err != nil {
			t.Errorf("upgrade handshake: %v", err)
			return
		}
		defer conn.Close()
		for {
			_, opcode, err := wsutil.ReadClientData(conn)
			if err != nil {
				return
			}
			if opcode == ws.OpText {
				textCommands.Add(1)
			}
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	client, err := dialNativeBrowser(ctx, "ws"+strings.TrimPrefix(server.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	client.close()
	if got := requests.Load(); got != 3 {
		t.Fatalf("websocket handshake attempts=%d, want two resets then success", got)
	}
	if got := textCommands.Load(); got != 0 {
		t.Fatalf("initial dial replayed %d CDP commands", got)
	}
}

func TestNativeBrowserDialCapsInitialHandshakeRetries(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack handshake: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := dialNativeBrowser(ctx, "ws"+strings.TrimPrefix(server.URL, "http"))
	if err == nil {
		t.Fatal("dial succeeded despite every handshake connection closing")
	}
	if got := requests.Load(); got != nativeBrowserSetupAttempts {
		t.Fatalf("websocket handshake attempts=%d, want bounded maximum %d", got, nativeBrowserSetupAttempts)
	}
}

func TestNativeBrowserDialDoesNotRetryUpgradeRejection(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "upgrade rejected", http.StatusForbidden)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := dialNativeBrowser(ctx, "ws"+strings.TrimPrefix(server.URL, "http"))
	if err == nil || requests.Load() != 1 {
		t.Fatalf("HTTP websocket rejection retried: requests=%d err=%v", requests.Load(), err)
	}
}

func TestNativeBrowserDialCancellationStopsHandshakeBackoff(t *testing.T) {
	var requests atomic.Int32
	firstClosed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack handshake: %v", err)
			return
		}
		_ = conn.Close()
		close(firstClosed)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		client, err := dialNativeBrowser(ctx, "ws"+strings.TrimPrefix(server.URL, "http"))
		if client != nil {
			client.close()
		}
		done <- err
	}()
	<-firstClosed
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || requests.Load() != 1 {
		t.Fatalf("handshake retry ignored cancellation: requests=%d err=%v", requests.Load(), err)
	}
}

func TestNativeDiscoveryLossClearsReadiness(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.discoveryUnavailable = true
	f.mu.Unlock()
	if _, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{}); !errors.Is(err, ErrNativeNotReady) || w.Ready() {
		t.Fatalf("unavailable browser retained readiness: %v ready=%v", err, w.Ready())
	}
}

func TestNativeDiagnosticReportsOnlyFiniteDiscoveryFailure(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	var diagnostics [][2]string
	w.cfg.Diagnostic = func(stage, reason string) {
		diagnostics = append(diagnostics, [2]string{stage, reason})
	}
	f.mu.Lock()
	f.discoveryUnavailable = true
	f.mu.Unlock()
	if err := w.Probe(context.Background()); !errors.Is(err, ErrNativeNotReady) {
		t.Fatalf("expected discovery failure, got %v", err)
	}
	if len(diagnostics) != 1 || diagnostics[0] != [2]string{"discovery", "operation_failed"} {
		t.Fatalf("unexpected safe diagnostics: %v", diagnostics)
	}
	for _, err := range []error{context.DeadlineExceeded, context.Canceled,
		ErrBrowserEventOverflow, ErrNativeOwnershipLost} {
		reason := nativeDiagnosticReason(err)
		if strings.Contains(reason, " ") || strings.Contains(reason, "https") || reason == "" {
			t.Fatalf("unsafe diagnostic reason %q", reason)
		}
	}
}

func TestNativePageMonitorDiagnosticsClassifyNavigationAndPreservePrimaryFailure(t *testing.T) {
	cases := []struct {
		name, errorText, wantReason string
		cleanup                     bool
	}{
		{name: "dns", errorText: "net::ERR_NAME_NOT_RESOLVED https://DNS_CANARY/path", wantReason: "navigation_dns"},
		{name: "connection", errorText: "net::ERR_CONNECTION_REFUSED https://CONNECTION_CANARY/path", wantReason: "navigation_connection"},
		{name: "tls", errorText: "net::ERR_CERT_AUTHORITY_INVALID https://TLS_CANARY/path", wantReason: "navigation_tls"},
		{name: "aborted", errorText: "net::ERR_ABORTED https://ABORT_CANARY/path", wantReason: "navigation_aborted"},
		{name: "http", errorText: "net::ERR_HTTP_RESPONSE_CODE_FAILURE https://HTTP_CANARY/path", wantReason: "navigation_http"},
		{name: "proxy", errorText: "net::ERR_PROXY_CONNECTION_FAILED https://PROXY_CANARY/path", wantReason: "navigation_proxy"},
		{name: "redirect", errorText: "net::ERR_TOO_MANY_REDIRECTS https://REDIRECT_CANARY/path", wantReason: "navigation_redirect"},
		{name: "empty", errorText: "net::ERR_EMPTY_RESPONSE https://EMPTY_CANARY/path", wantReason: "navigation_empty_response"},
		{name: "unknown", errorText: "browser supplied arbitrary detail https://UNKNOWN_CANARY/path", wantReason: "navigation_other"},
		{name: "navigation remains primary after cleanup failure", errorText: "net::ERR_NAME_NOT_RESOLVED https://CLEANUP_CANARY/path", wantReason: "navigation_dns", cleanup: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			f := newNativeFixture(t)
			f.navigationError = test.errorText
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.failCleanup = test.cleanup
			f.mu.Unlock()
			diagnostic := NewPageMonitorDiagnostic(strings.Repeat("a", 64), 42)
			ctx := WithPageMonitorDiagnostic(context.Background(), diagnostic)
			_, err := w.Fetch(ctx, "https://origin.example/", NativeBrowserOptions{})
			if err == nil || errors.Is(err, ErrNativeUnsupported) {
				t.Fatalf("Fetch error = %v, want navigation failure", err)
			}
			if strings.Contains(err.Error(), "CANARY") || strings.Contains(err.Error(), "arbitrary detail") {
				t.Fatalf("navigation error leaked browser text: %v", err)
			}
			if test.cleanup && (!errors.Is(err, ErrNativeOwnershipLost) || w.Ready()) {
				t.Fatalf("cleanup failure changed fencing outcome: err=%v ready=%v", err, w.Ready())
			}
			stage, reason := diagnostic.Details()
			if stage != "navigate" || reason != test.wantReason {
				t.Fatalf("scoped diagnostic = %s/%s, want navigate/%s", stage, reason, test.wantReason)
			}
		})
	}
}

func TestNativePageMonitorDiagnosticsIncludeEvaluationAndEarlySetupFailures(t *testing.T) {
	cases := []struct {
		name, stage, reason string
		fatal               bool
		configure           func(*nativeFixture)
	}{
		{name: "evaluation exception", stage: "dom", reason: "evaluation_failed", configure: func(f *nativeFixture) { f.evaluationException = true }},
		{name: "navigation protocol error", stage: "navigate", reason: "protocol_error", configure: func(f *nativeFixture) { f.failNavigate = true }},
		{name: "evaluation protocol error", stage: "dom", reason: "protocol_error", configure: func(f *nativeFixture) { f.failEvaluate = true }},
		{name: "context setup", stage: "create_context", reason: "protocol_error", fatal: true, configure: func(f *nativeFixture) { f.failCreateContext = true }},
		{name: "target setup", stage: "create_target", reason: "protocol_error", fatal: true, configure: func(f *nativeFixture) { f.failCreateTarget = true }},
		{name: "attach setup", stage: "attach_target", reason: "protocol_error", fatal: true, configure: func(f *nativeFixture) { f.failAttach = true }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			f := newNativeFixture(t)
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			test.configure(f)
			f.mu.Unlock()
			diagnostic := NewPageMonitorDiagnostic(strings.Repeat("b", 64), 83)
			ctx := WithPageMonitorDiagnostic(context.Background(), diagnostic)
			_, err := w.Fetch(ctx, "https://origin.example/", NativeBrowserOptions{})
			if err == nil {
				t.Fatal("Fetch unexpectedly succeeded")
			}
			if strings.Contains(err.Error(), "CANARY") || strings.Contains(err.Error(), "EXCEPTION") || strings.Contains(err.Error(), "JS_CANARY") {
				t.Fatalf("native error leaked browser payload: %v", err)
			}
			stage, reason := diagnostic.Details()
			if stage != test.stage || reason != test.reason {
				t.Fatalf("scoped diagnostic = %s/%s, want %s/%s", stage, reason, test.stage, test.reason)
			}
			if test.fatal {
				select {
				case failure := <-w.Fatal():
					want := "native_browser_worker_fatal stage=" + test.stage + " reason=protocol_error_-32000"
					if !errors.Is(failure, ErrNativeWorkerFatal) || failure.Error() != want {
						t.Fatalf("fatal diagnostic = %v, want %s", failure, want)
					}
				default:
					t.Fatal("allocation failure did not taint worker")
				}
			}
		})
	}
}

func TestNativeIdleReadinessRejectsUnavailableOrReplacedBrowser(t *testing.T) {
	for _, mode := range []string{"unavailable", "replacement", "timeout"} {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !w.CheckReady(context.Background()) {
			t.Fatal("healthy verified generation not ready")
		}
		f.mu.Lock()
		switch mode {
		case "unavailable":
			f.discoveryUnavailable = true
		case "replacement":
			f.discoveryID = "new-browser-generation"
		case "timeout":
			f.discoveryDelay = time.Second
		}
		f.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		started := time.Now()
		ready := w.CheckReady(ctx)
		cancel()
		if ready || w.Ready() {
			t.Fatalf("idle health accepted %s", mode)
		}
		if mode == "timeout" && time.Since(started) > 500*time.Millisecond {
			t.Fatal("idle health exceeded caller budget")
		}
		f.mu.Lock()
		f.discoveryUnavailable = false
		f.discoveryID = "native"
		f.discoveryDelay = 0
		f.mu.Unlock()
		if mode == "replacement" {
			if w.CheckReady(context.Background()) || w.Ready() {
				t.Fatal("replacement generation recovered the worker")
			}
			if fatal, ok := <-w.Fatal(); !ok || !errors.Is(fatal, ErrNativeWorkerFatal) {
				t.Fatalf("generation replacement did not trigger fatal lifecycle: %v open=%v", fatal, ok)
			}
		} else if !w.CheckReady(context.Background()) || !w.Ready() {
			t.Fatalf("same verified generation did not recover after %s", mode)
		}
	}
}

func TestNativeTransientDiscoveryTimeoutRecoversOnlySameVerifiedGeneration(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if w.CheckReady(context.Background()) {
		t.Fatal("CheckReady bootstrapped readiness before an active probe")
	}
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !w.CheckReady(context.Background()) {
		t.Fatal("healthy verified generation not ready")
	}

	f.mu.Lock()
	f.discoveryDelay = time.Second
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	if w.CheckReady(ctx) {
		cancel()
		t.Fatal("readiness check accepted a discovery timeout")
	}
	cancel()

	f.mu.Lock()
	f.discoveryDelay = 0
	f.mu.Unlock()
	current, err := configuredBrowserEndpoint(context.Background(), f.server.URL)
	if err != nil {
		t.Fatalf("fixture discovery did not recover: %v", err)
	}
	w.mu.Lock()
	original := w.generation
	ready, tainted := w.ready, w.tainted
	w.mu.Unlock()
	if current != original || ready || tainted {
		t.Fatalf("expected unchanged generation with cleared readiness: same=%v ready=%v tainted=%v", current == original, ready, tainted)
	}
	if !w.CheckReady(context.Background()) || !w.Ready() {
		t.Fatal("CheckReady did not recover after successful discovery of the unchanged generation")
	}
}

func TestNativeFatalSignalIsOneShotAndConcurrentTaintIsIdempotent(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	fatal := w.Fatal()
	w.taint("events", "owned_detach")
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.taint("events", "client_disconnected")
		}()
	}
	wg.Wait()
	select {
	case err, ok := <-fatal:
		if !ok || !errors.Is(err, ErrNativeWorkerFatal) || err.Error() != "native_browser_worker_fatal stage=events reason=owned_detach" {
			t.Fatalf("fatal notification = %v, open=%v", err, ok)
		}
	case <-time.After(time.Second):
		t.Fatal("permanent taint did not notify")
	}
	if _, ok := <-fatal; ok {
		t.Fatal("fatal channel emitted more than one notification")
	}
}

func TestNativeNonFatalLifecycleCasesDoNotSignalFatal(t *testing.T) {
	t.Run("normal close", func(t *testing.T) {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		select {
		case err, ok := <-w.Fatal():
			t.Fatalf("normal close signaled fatal: %v open=%v", err, ok)
		default:
		}
	})
	t.Run("transient discovery", func(t *testing.T) {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.discoveryUnavailable = true
		f.mu.Unlock()
		if w.CheckReady(context.Background()) {
			t.Fatal("unavailable discovery remained ready")
		}
		select {
		case err, ok := <-w.Fatal():
			t.Fatalf("transient discovery signaled fatal: %v open=%v", err, ok)
		default:
		}
	})
	t.Run("owned crash recovery", func(t *testing.T) {
		f := newNativeFixture(t)
		f.mu.Lock()
		f.targetCrashed = true
		f.mu.Unlock()
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{}); !errors.Is(err, ErrNativeTargetCrashed) || !w.Ready() {
			t.Fatalf("owned crash did not recover: err=%v ready=%v", err, w.Ready())
		}
		select {
		case err, ok := <-w.Fatal():
			t.Fatalf("owned crash signaled fatal: %v open=%v", err, ok)
		default:
		}
	})
}

func TestNativeCheckReadyPreservesHealthyActiveWorkerButDoesNotRecoverDuringJob(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.discoveryDelay = time.Second
	f.mu.Unlock()

	w.mu.Lock()
	w.operations[0] = func(error) {}
	w.mu.Unlock()
	started := time.Now()
	if !w.CheckReady(context.Background()) || !w.Ready() {
		t.Fatal("healthy active worker became unavailable")
	}
	if time.Since(started) > 100*time.Millisecond {
		t.Fatal("active readiness unnecessarily waited on discovery")
	}

	w.mu.Lock()
	w.ready = false // Simulate a transient failure observed by the active job.
	w.mu.Unlock()
	if w.CheckReady(context.Background()) || w.Ready() {
		t.Fatal("active worker recovered after readiness had been cleared")
	}
	w.mu.Lock()
	delete(w.operations, 0)
	w.mu.Unlock()
	f.mu.Lock()
	f.discoveryDelay = 0
	f.mu.Unlock()
	if !w.CheckReady(context.Background()) || !w.Ready() {
		t.Fatal("same generation did not recover after the active job ended")
	}
}

func TestNativeAtomicContextDisposalDoesNotCloseTargetFirst(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	seenDispose := false
	for _, method := range f.methods {
		if method == "Target.closeTarget" || method == "Target.detachFromTarget" {
			t.Fatalf("racy pre-disposal target/session closure: %s", method)
		}
		seenDispose = seenDispose || method == "Target.disposeBrowserContext"
	}
	if !seenDispose || len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("atomic cleanup unconfirmed: %v %v", f.contexts, f.targets)
	}
}

func TestNativeMainFrameStatusIgnoresIframeDocument(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.childStatus = 429
	f.mu.Unlock()
	got, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if err != nil || got.StatusCode != 200 {
		t.Fatalf("iframe document replaced main status: %+v %v", got, err)
	}
}

func TestNativeDownloadsUseOwnedFrameIDsNotTargetIDs(t *testing.T) {
	for _, frame := range []string{"main-frame", "child-frame", "foreign-frame"} {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.downloadFrame = frame
		f.mu.Unlock()
		_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		if frame == "foreign-frame" {
			if err != nil {
				t.Fatalf("foreign download affected own job: %v", err)
			}
		} else if !errors.Is(err, ErrNativeUnsupported) {
			t.Fatalf("owned frame download not denied: %s %v", frame, err)
		}
	}
}

func TestNativeNavigateDownloadWithoutEventIsUnsupported(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.navigateDownload = true
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, ErrNativeUnsupported) || !w.Ready() {
		t.Fatalf("download result not classified without event: %v ready=%v", err, w.Ready())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatalf("download leaked owned resources or changed foreign target: %v %v", f.contexts, f.targets)
	}
}

func TestNativeCumulativeRequestBudgetIncludesFinishedZeroByteRequests(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.requestBurst = 129
	f.mu.Unlock()
	_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
	if !errors.Is(err, extractor.ErrWireLimit) || NativeResourceLimitReason(err) != "request_count" {
		t.Fatalf("sequential zero-byte requests bypassed job budget: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	continued := 0
	for _, method := range f.methods {
		if method == "Fetch.continueRequest" {
			continued++
		}
	}
	if continued != 128 {
		t.Fatalf("continued %d requests before cumulative rejection, want 128", continued)
	}
	if !w.Ready() || len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
		t.Fatal("request-budget rejection lost readiness or owned cleanup")
	}
}

func TestNativeNavigationErrorPreservesEarlierMainHTTPStatus(t *testing.T) {
	for i := 0; i < 20; i++ {
		f := newNativeFixture(t)
		f.status = 429
		f.navigationError = "net::ERR_HTTP_RESPONSE_CODE_FAILURE"
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		var status *PublicHTTPStatusError
		if !errors.As(err, &status) || status.StatusCode != 429 {
			t.Fatalf("iteration %d: expected HTTP 429, got %v", i, err)
		}
	}
}

func TestNativeLoadingFailureCorrelatesMainDocument(t *testing.T) {
	for _, tc := range []struct{ name, frame, kind, want string }{
		{"main", "main-frame", "Document", "navigation_proxy"},
		{"child", "child-frame", "Document", "navigation_other"},
		{"subresource", "main-frame", "XHR", "navigation_other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeFixture(t)
			f.navigationError = "arbitrary detail SECRET_CANARY"
			f.loadingFailure = "net::ERR_PROXY_CONNECTION_FAILED SECRET_CANARY"
			f.loadingFailureFrame, f.loadingFailureType = tc.frame, tc.kind
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			diagnostic := NewPageMonitorDiagnostic(strings.Repeat("a", 64), 42)
			_, err := w.Fetch(WithPageMonitorDiagnostic(context.Background(), diagnostic), "https://origin.example/", NativeBrowserOptions{})
			if err == nil || strings.Contains(err.Error(), "SECRET_CANARY") {
				t.Fatalf("unsafe result: %v", err)
			}
			stage, reason := diagnostic.Details()
			if stage != "navigate" || reason != tc.want {
				t.Fatalf("got %s/%s, want navigate/%s", stage, reason, tc.want)
			}
		})
	}
}

func TestNativeNavigationErrorPreservesPendingPolicyAndDownload(t *testing.T) {
	for _, tc := range []struct {
		name             string
		policy, download bool
	}{
		{"policy", true, false}, {"download", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeFixture(t)
			f.navigationError = "net::ERR_EMPTY_RESPONSE"
			if tc.policy {
				f.pausedBurst, f.policyEventAt, f.policyRPCDelay = 1, 1, 20*time.Millisecond
			}
			f.navigateDownload = tc.download
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			if tc.policy && !errors.Is(err, ErrUnsafePublicURL) {
				t.Fatalf("policy lost: %v", err)
			}
			if tc.download && !errors.Is(err, ErrNativeUnsupported) {
				t.Fatalf("download lost: %v", err)
			}
		})
	}
}

func TestNativeDocumentResponseFailureByFrame(t *testing.T) {
	for _, tc := range []struct {
		name, frame, url string
		allowed          bool
	}{
		{"owned child frame", "child-frame", "https://assets.example/embedded.html", true},
		{"main frame", "main-frame", "https://origin.example/", false},
		{"unknown frame", "unknown-frame", "https://assets.example/embedded.html", false},
		{"unsafe child URL", "child-frame", "http://127.0.0.1/blocked", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeFixture(t)
			f.childStatus = http.StatusOK
			f.responseFailureFrame, f.responseFailureURL = tc.frame, tc.url
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			if tc.allowed {
				if err != nil || len(doc.HTML) == 0 {
					t.Fatalf("owned child failure discarded the main document: %v", err)
				}
			} else if err == nil || len(doc.HTML) != 0 {
				t.Fatalf("unsafe or unverified document failure did not terminate rendering: %v", err)
			}
		})
	}
}

func TestNativeMainHTTPStatusSurvivesLoadingFailureOrdering(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("status_after_loading_failure_%t", after), func(t *testing.T) {
			f := newNativeFixture(t)
			f.status, f.statusAfterFailure = 429, after
			f.navigationError = "net::ERR_HTTP_RESPONSE_CODE_FAILURE"
			f.loadingFailure = "net::ERR_ABORTED"
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			var status *PublicHTTPStatusError
			if !errors.As(err, &status) || status.StatusCode != 429 {
				t.Fatalf("HTTP status lost: %v", err)
			}
		})
	}
}

func TestNativeMainHTTPStatusSameRequestWithoutFrameID(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("status_after_loading_failure_%t", after), func(t *testing.T) {
			f := newNativeFixture(t)
			f.status, f.statusAfterFailure, f.sameRequestNoFrame = 429, after, true
			f.navigationError = "net::ERR_HTTP_RESPONSE_CODE_FAILURE"
			f.loadingFailure = "net::ERR_ABORTED"
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			var status *PublicHTTPStatusError
			if !errors.As(err, &status) || status.StatusCode != 429 {
				t.Fatalf("HTTP status lost: %v", err)
			}
		})
	}
}

func TestNativeFrameFallbackDoesNotTreatSubresourceAsDocument(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("status_after_loading_failure_%t", after), func(t *testing.T) {
			f := newNativeFixture(t)
			f.status, f.statusAfterFailure, f.sameRequestNoFrame = 429, after, true
			f.navigationError = "net::ERR_EMPTY_RESPONSE"
			f.loadingFailure, f.loadingFailureType = "net::ERR_ABORTED", "XHR"
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			var status *PublicHTTPStatusError
			if err == nil || errors.As(err, &status) {
				t.Fatalf("subresource classified as main HTTP: %v", err)
			}
		})
	}
}

// This control-plane fake is independent of the CDP mutex, so slow publisher
// events cannot fabricate a failed budget status read.
func (f *nativeFixture) serveBudget(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer sixteen-byte-token" {
		w.WriteHeader(401)
		return
	}
	f.budgetMu.Lock()
	defer f.budgetMu.Unlock()
	if f.budgetReceipts == nil {
		f.budgetReceipts = map[string]nativeBudgetReceipt{}
	}
	if r.Method == "POST" {
		var in struct {
			Limit int64 `json:"wire_limit_bytes"`
			TTL   int64 `json:"ttl_ms"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		f.budgetNext++
		id := fmt.Sprintf("%032x", f.budgetNext)
		token := fmt.Sprintf("%064x", f.budgetNext)
		f.budgetReceipts[id] = nativeBudgetReceipt{Version: "1", ID: id, Limit: in.Limit}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "budget_id": id, "proxy_token": token, "wire_limit_bytes": in.Limit, "ttl_ms": in.TTL})
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/render-budgets/")
	receipt, ok := f.budgetReceipts[id]
	if !ok {
		w.WriteHeader(404)
		return
	}
	if r.Method == "DELETE" {
		time.Sleep(f.budgetRevokeDelay)
		receipt.Revoked = true
		f.budgetReceipts[id] = receipt
	}
	json.NewEncoder(w).Encode(receipt)
}
