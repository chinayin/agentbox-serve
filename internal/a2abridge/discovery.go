package a2abridge

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
)

const discoverTimeout = 10 * time.Second

// PeerInfo 表示一次动态发现探测到的对端 Agent 信息。
type PeerInfo struct {
	BaseURL string         `json:"base_url"`
	Online  bool           `json:"online"`
	Error   string         `json:"error,omitempty"`
	Card    *a2a.AgentCard `json:"card,omitempty"`
}

// Discoverer 抽象对端 Agent 的发现机制，便于从静态 peers 平滑扩展到单 Namespace K8s Service Label 发现。
type Discoverer interface {
	Discover(ctx context.Context, skillID string) ([]PeerInfo, error)
}

// StaticDiscoverer 基于配置的 peer URL 列表并发解析标准 /.well-known/agent-card.json。
type StaticDiscoverer struct {
	peers    []string
	resolver *agentcard.Resolver
}

// NewStaticDiscoverer 创建基于静态地址列表的 A2A 发现器。
func NewStaticDiscoverer(peers []string, httpClient *http.Client) *StaticDiscoverer {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: discoverTimeout}
	}
	clean := make([]string, 0, len(peers))
	for _, p := range peers {
		if trimmed := strings.TrimRight(strings.TrimSpace(p), "/"); trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	return &StaticDiscoverer{
		peers:    clean,
		resolver: agentcard.NewResolver(httpClient),
	}
}

// Discover 并发拉取所有 peer 的 AgentCard；当 skillID 非空时只返回声明了该技能的在线 Agent。
func (d *StaticDiscoverer) Discover(ctx context.Context, skillID string) ([]PeerInfo, error) {
	results := make([]PeerInfo, len(d.peers))
	var wg sync.WaitGroup

	for i, baseURL := range d.peers {
		wg.Add(1)
		go func(idx int, url string) {
			defer wg.Done()
			probeCtx, cancel := context.WithTimeout(ctx, discoverTimeout)
			defer cancel()

			card, err := d.resolver.Resolve(probeCtx, url)
			if err != nil {
				results[idx] = PeerInfo{BaseURL: url, Online: false, Error: err.Error()}
				return
			}
			results[idx] = PeerInfo{BaseURL: url, Online: true, Card: card}
		}(i, baseURL)
	}
	wg.Wait()

	if strings.TrimSpace(skillID) == "" {
		return results, nil
	}
	return filterBySkill(results, skillID), nil
}

func filterBySkill(peers []PeerInfo, skillID string) []PeerInfo {
	matched := make([]PeerInfo, 0, len(peers))
	for _, p := range peers {
		if !p.Online || p.Card == nil {
			continue
		}
		hasSkill := slices.ContainsFunc(p.Card.Skills, func(s a2a.AgentSkill) bool {
			return s.ID == skillID
		})
		if hasSkill {
			matched = append(matched, p)
		}
	}
	return matched
}
