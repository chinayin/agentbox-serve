package a2abridge

import (
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// SkillSpec 描述配置中声明的单个 A2A 技能。
type SkillSpec struct {
	ID          string
	Name        string
	Description string
	Tags        []string
	Examples    []string
}

// CardSpec 描述构造标准 A2A AgentCard 所需的元信息。
type CardSpec struct {
	Name        string
	Description string
	Version     string
	PublicURL   string
	RequireAuth bool
	Skills      []SkillSpec
}

// BuildAgentCard 按 A2A v1.0 规范生成包含 HTTP+JSON 与 JSON-RPC 双传输声明的 AgentCard。
func BuildAgentCard(spec CardSpec) *a2a.AgentCard {
	baseURL := strings.TrimRight(spec.PublicURL, "/")
	skills := make([]a2a.AgentSkill, 0, len(spec.Skills))
	for _, s := range spec.Skills {
		skills = append(skills, a2a.AgentSkill{
			ID:          s.ID,
			Name:        s.Name,
			Description: s.Description,
			Tags:        s.Tags,
			Examples:    s.Examples,
			InputModes:  []string{"text/plain", "application/json"},
			OutputModes: []string{"application/json", "text/plain"},
		})
	}

	card := &a2a.AgentCard{
		Name:        spec.Name,
		Description: spec.Description,
		Version:     spec.Version,
		SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(baseURL+"/a2a", a2a.TransportProtocolHTTPJSON),
			a2a.NewAgentInterface(baseURL+"/a2a/rpc", a2a.TransportProtocolJSONRPC),
		},
		Capabilities: a2a.AgentCapabilities{
			Streaming:         true,
			PushNotifications: false,
		},
		DefaultInputModes:  []string{"text/plain", "application/json"},
		DefaultOutputModes: []string{"application/json", "text/plain"},
		Skills:             skills,
	}

	if spec.RequireAuth {
		schemeName := a2a.SecuritySchemeName("bearerAuth")
		card.SecuritySchemes = a2a.NamedSecuritySchemes{
			schemeName: a2a.HTTPAuthSecurityScheme{
				Scheme:      "Bearer",
				Description: "Bearer token authentication required for A2A endpoints",
			},
		}
		card.SecurityRequirements = a2a.SecurityRequirementsOptions{
			a2a.SecurityRequirements{
				schemeName: a2a.SecuritySchemeScopes{},
			},
		}
	}
	return card
}
