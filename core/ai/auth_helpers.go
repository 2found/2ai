package ai

import (
	"context"
)

type ProviderAuthInteraction struct {
	Context context.Context
	Prompt  func(context.Context, *Object) (any, error)
	Notify  func(*Object)
}
