package mcp

import (
	"context"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
	kitmcp "github.com/stopyellingatme/spinup/kit/x/mcp"
)

// whoamiOutput describes the API key of the request. The key is the principal:
// UserID is the maker of the key, and Role is the role of the key.
type whoamiOutput struct {
	UserID   int64  `json:"user_id"`
	TenantID int64  `json:"tenant_id"`
	Role     string `json:"role"`
	KeyName  string `json:"key_name"`
	KeyScope string `json:"key_scope"`
	PlanName string `json:"plan_name"`
}

func registerWhoami(s *kitmcp.Server) {
	kitmcp.Tool(s, kitmcp.ToolDef{
		Name:        "whoami",
		Description: "Returns the API key, its tenant, its role, and its maker.",
		ReadOnly:    true,
	}, func(ctx context.Context, _ struct{}) (whoamiOutput, error) {
		user, _ := auth.UserFrom(ctx)
		key, _ := apikeys.KeyFrom(ctx)
		return whoamiOutput{
			UserID:   user.ID,
			TenantID: user.TenantID,
			Role:     user.Role,
			KeyName:  key.Key.Name,
			KeyScope: string(key.Key.Scope),
			PlanName: key.PlanName,
		}, nil
	})
}
