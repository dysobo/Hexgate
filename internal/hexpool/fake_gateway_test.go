package hexpool

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Qoo-330ml/Hexgate/pkg/hexpoolproto"
)

type fakeGatewayNode struct {
	ID             string
	Name           string
	Status         string
	ApplySecret    string
	Token          string
	ClaimableToken string
}

type fakeGatewayWSClient struct {
	nodeID  string
	conn    *websocket.Conn
	writeMu sync.Mutex
}

func (c *fakeGatewayWSClient) sendJSON(msg hexpoolproto.WSMessage) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return websocket.JSON.Send(c.conn, msg)
}

// fakeHexPoolGateway is a lightweight in-memory test double implementing the HexPool v1
// HTTP + WebSocket protocol for client integration tests without importing the gateway server.
type fakeHexPoolGateway struct {
	srv *httptest.Server

	mu        sync.Mutex
	seq       int
	nodesByID map[string]*fakeGatewayNode
	nodesByTk map[string]*fakeGatewayNode
	resources map[string]hexpoolproto.ResourceMetadata
	holders   map[string]map[string]bool // sha1 -> nodeID -> true
	wsClients map[string]*fakeGatewayWSClient
	pending   map[string]chan hexpoolproto.WSMessage
}

func newFakeHexPoolGateway(t *testing.T) *fakeHexPoolGateway {
	t.Helper()
	g := &fakeHexPoolGateway{
		nodesByID: make(map[string]*fakeGatewayNode),
		nodesByTk: make(map[string]*fakeGatewayNode),
		resources: make(map[string]hexpoolproto.ResourceMetadata),
		holders:   make(map[string]map[string]bool),
		wsClients: make(map[string]*fakeGatewayWSClient),
		pending:   make(map[string]chan hexpoolproto.WSMessage),
	}
	g.srv = httptest.NewServer(g)
	t.Cleanup(func() {
		g.Close()
	})
	return g
}

func (g *fakeHexPoolGateway) URL() string {
	return g.srv.URL
}

func (g *fakeHexPoolGateway) Close() {
	g.mu.Lock()
	for _, cl := range g.wsClients {
		if cl != nil && cl.conn != nil {
			_ = cl.conn.Close()
		}
	}
	g.wsClients = make(map[string]*fakeGatewayWSClient)
	g.mu.Unlock()
	if g.srv != nil {
		g.srv.Close()
	}
}

func (g *fakeHexPoolGateway) authNode(r *http.Request) *fakeGatewayNode {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	tok := ""
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		tok = strings.TrimSpace(auth[7:])
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	n := g.nodesByTk[tok]
	if n == nil || n.Status != hexpoolproto.NodeStatusApproved {
		return nil
	}
	return n
}

func writeTestJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (g *fakeHexPoolGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/hexpool/admin/api/invites":
		g.mu.Lock()
		g.seq++
		code := fmt.Sprintf("HP-TEST-%d", g.seq)
		g.mu.Unlock()
		writeTestJSON(w, http.StatusOK, map[string]any{"code": code})

	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/hexpool/admin/api/nodes/") && strings.HasSuffix(r.URL.Path, "/approve"):
		nodeID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/hexpool/admin/api/nodes/"), "/approve")
		g.mu.Lock()
		n := g.nodesByID[nodeID]
		if n == nil {
			g.mu.Unlock()
			writeTestJSON(w, http.StatusNotFound, map[string]any{"error": "node not found"})
			return
		}
		g.seq++
		tok := fmt.Sprintf("hpt_test_%d", g.seq)
		n.Status = hexpoolproto.NodeStatusApproved
		n.Token = tok
		n.ClaimableToken = tok
		g.nodesByTk[tok] = n
		g.mu.Unlock()
		writeTestJSON(w, http.StatusOK, map[string]any{"node_id": nodeID, "status": n.Status})

	case r.Method == http.MethodPost && r.URL.Path == "/hexpool/v1/nodes/apply":
		var req hexpoolproto.ApplyNodeRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		g.mu.Lock()
		g.seq++
		n := &fakeGatewayNode{
			ID:          fmt.Sprintf("node_%d", g.seq),
			Name:        req.NodeName,
			Status:      hexpoolproto.NodeStatusPending,
			ApplySecret: fmt.Sprintf("apply_%d", g.seq),
		}
		g.nodesByID[n.ID] = n
		g.mu.Unlock()
		writeTestJSON(w, http.StatusOK, hexpoolproto.ApplyNodeResponse{
			NodeID:      n.ID,
			Status:      n.Status,
			ApplySecret: n.ApplySecret,
		})

	case r.Method == http.MethodPost && r.URL.Path == "/hexpool/v1/nodes/apply-status":
		var req hexpoolproto.ApplyStatusRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		g.mu.Lock()
		n := g.nodesByID[req.NodeID]
		if n == nil || n.ApplySecret != req.ApplySecret {
			g.mu.Unlock()
			writeTestJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid apply secret"})
			return
		}
		tok := n.ClaimableToken
		n.ClaimableToken = ""
		status := n.Status
		g.mu.Unlock()
		writeTestJSON(w, http.StatusOK, hexpoolproto.ApplyStatusResponse{
			NodeID:    req.NodeID,
			Status:    status,
			NodeToken: tok,
		})

	case r.Method == http.MethodPost && r.URL.Path == "/hexpool/v1/nodes/register":
		var req hexpoolproto.RegisterNodeRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		g.mu.Lock()
		g.seq++
		tok := fmt.Sprintf("hpt_reg_%d", g.seq)
		n := &fakeGatewayNode{
			ID:     fmt.Sprintf("node_%d", g.seq),
			Name:   req.NodeName,
			Status: hexpoolproto.NodeStatusApproved,
			Token:  tok,
		}
		g.nodesByID[n.ID] = n
		g.nodesByTk[tok] = n
		g.mu.Unlock()
		writeTestJSON(w, http.StatusOK, hexpoolproto.RegisterNodeResponse{
			NodeID:    n.ID,
			NodeToken: tok,
			Status:    n.Status,
		})

	case r.Method == http.MethodGet && r.URL.Path == "/hexpool/v1/ws":
		node := g.authNode(r)
		if node == nil {
			writeTestJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		wsSrv := websocket.Server{
			Handshake: func(_ *websocket.Config, _ *http.Request) error { return nil },
			Handler: func(conn *websocket.Conn) {
				cl := &fakeGatewayWSClient{nodeID: node.ID, conn: conn}
				g.mu.Lock()
				g.wsClients[node.ID] = cl
				g.mu.Unlock()
				defer func() {
					g.mu.Lock()
					if g.wsClients[node.ID] == cl {
						delete(g.wsClients, node.ID)
					}
					g.mu.Unlock()
					_ = conn.Close()
				}()
				for {
					var msg hexpoolproto.WSMessage
					if err := websocket.JSON.Receive(conn, &msg); err != nil {
						return
					}
					switch msg.Type {
					case hexpoolproto.WSTypePing:
						_ = cl.sendJSON(hexpoolproto.WSMessage{Type: hexpoolproto.WSTypePong, TS: time.Now().Unix()})
					case hexpoolproto.WSTypeChallengeResp:
						g.mu.Lock()
						ch := g.pending[msg.RequestID]
						delete(g.pending, msg.RequestID)
						g.mu.Unlock()
						if ch != nil {
							select {
							case ch <- msg:
							default:
							}
						}
					}
				}
			},
		}
		wsSrv.ServeHTTP(w, r)

	case r.Method == http.MethodPost && r.URL.Path == "/hexpool/v1/resources/batch-upsert":
		node := g.authNode(r)
		if node == nil {
			writeTestJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req hexpoolproto.BatchUpsertRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		g.mu.Lock()
		upserted := 0
		for _, item := range req.Items {
			sha, err := hexpoolproto.ValidateSHA1(item.SHA1)
			if err != nil || item.FileSize <= 0 || strings.TrimSpace(item.FileName) == "" {
				continue
			}
			item.SHA1 = sha
			g.resources[sha] = item
			if g.holders[sha] == nil {
				g.holders[sha] = make(map[string]bool)
			}
			g.holders[sha][node.ID] = true
			upserted++
		}
		g.mu.Unlock()
		writeTestJSON(w, http.StatusOK, hexpoolproto.BatchUpsertResponse{Upserted: upserted})

	case r.Method == http.MethodPost && r.URL.Path == "/hexpool/v1/resources/batch-delete":
		node := g.authNode(r)
		if node == nil {
			writeTestJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req hexpoolproto.BatchDeleteRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		g.mu.Lock()
		deleted := 0
		for _, raw := range req.SHA1s {
			sha, err := hexpoolproto.ValidateSHA1(raw)
			if err != nil {
				continue
			}
			if hm := g.holders[sha]; hm != nil && hm[node.ID] {
				delete(hm, node.ID)
				deleted++
				if len(hm) == 0 {
					delete(g.holders, sha)
					delete(g.resources, sha)
				}
			}
		}
		g.mu.Unlock()
		writeTestJSON(w, http.StatusOK, hexpoolproto.BatchDeleteResponse{Deleted: deleted})

	case r.Method == http.MethodGet && r.URL.Path == "/hexpool/v1/resources":
		if g.authNode(r) == nil {
			writeTestJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		g.mu.Lock()
		items := make([]hexpoolproto.ResourceItem, 0, len(g.resources))
		for sha, meta := range g.resources {
			hm := g.holders[sha]
			onlineCnt := 0
			for nid := range hm {
				if g.wsClients[nid] != nil {
					onlineCnt++
				}
			}
			items = append(items, hexpoolproto.ResourceItem{
				SHA1:               meta.SHA1,
				FileSize:           meta.FileSize,
				FileName:           meta.FileName,
				MediaType:          meta.MediaType,
				TMDBID:             meta.TMDBID,
				TMDBTitle:          meta.TMDBTitle,
				TMDBYear:           meta.TMDBYear,
				Season:             meta.Season,
				Episode:            meta.Episode,
				Quality:            meta.Quality,
				Source:             meta.Source,
				VideoCodec:         meta.VideoCodec,
				OnlineHoldersCount: onlineCnt,
				TotalHoldersCount:  len(hm),
				UpdatedAt:          time.Now().Unix(),
			})
		}
		g.mu.Unlock()
		writeTestJSON(w, http.StatusOK, hexpoolproto.ResourceListResponse{
			Items:    items,
			Total:    int64(len(items)),
			Page:     1,
			PageSize: len(items),
		})

	case r.Method == http.MethodPost && r.URL.Path == "/hexpool/v1/challenge":
		requester := g.authNode(r)
		if requester == nil {
			writeTestJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req hexpoolproto.ChallengeRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		sha, err := hexpoolproto.ValidateSHA1(req.SHA1)
		if err != nil {
			writeTestJSON(w, http.StatusBadRequest, hexpoolproto.ChallengeResponse{OK: false, ErrorCode: hexpoolproto.ErrCodeInvalidRange})
			return
		}

		g.mu.Lock()
		var holderCl *fakeGatewayWSClient
		var holderName string
		for nid := range g.holders[sha] {
			if nid == requester.ID {
				continue
			}
			if cl := g.wsClients[nid]; cl != nil {
				holderCl = cl
				if n := g.nodesByID[nid]; n != nil {
					holderName = n.Name
				}
				break
			}
		}
		if holderCl == nil {
			g.mu.Unlock()
			writeTestJSON(w, http.StatusOK, hexpoolproto.ChallengeResponse{
				RequestID: req.RequestID,
				OK:        false,
				ErrorCode: hexpoolproto.ErrCodeNoOnlineHolder,
				ErrorMsg:  "no online holders available",
			})
			return
		}
		g.seq++
		chReqID := fmt.Sprintf("ch_%d", g.seq)
		respCh := make(chan hexpoolproto.WSMessage, 1)
		g.pending[chReqID] = respCh
		g.mu.Unlock()

		if err := holderCl.sendJSON(hexpoolproto.WSMessage{
			Type:         hexpoolproto.WSTypeChallengeReq,
			RequestID:    chReqID,
			SHA1:         sha,
			SignCheck:    req.SignCheck,
			DeadlineUnix: time.Now().Add(5 * time.Second).Unix(),
		}); err != nil {
			writeTestJSON(w, http.StatusOK, hexpoolproto.ChallengeResponse{
				RequestID: req.RequestID,
				OK:        false,
				ErrorCode: hexpoolproto.ErrCodeInternal,
				ErrorMsg:  err.Error(),
			})
			return
		}
		select {
		case wsResp := <-respCh:
			writeTestJSON(w, http.StatusOK, hexpoolproto.ChallengeResponse{
				RequestID:       req.RequestID,
				OK:              wsResp.OK,
				SignVal:         wsResp.SignVal,
				HolderNodeAlias: holderName,
				ErrorCode:       wsResp.ErrorCode,
				ErrorMsg:        wsResp.ErrorMsg,
			})
		case <-time.After(5 * time.Second):
			writeTestJSON(w, http.StatusOK, hexpoolproto.ChallengeResponse{
				RequestID: req.RequestID,
				OK:        false,
				ErrorCode: hexpoolproto.ErrCodeChallengeTimeout,
			})
		}

	default:
		w.WriteHeader(http.StatusNotFound)
	}
}
