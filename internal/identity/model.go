// Package identity хранит тенанта и операции над ним.
package identity

import "github.com/google/uuid"

// Tenant это открытые поля тенанта. Deploy-токена здесь нет.
type Tenant struct {
	ID             uuid.UUID
	Name           string
	DeployTokenSet bool
}
