package ai

import (
	"context"
	"time"
)

type OAuthLoginOptions struct{ GetDeviceID func() string }

type OAuthAuth struct {
	Name           string
	IsSubscription *bool
	LoginLabel     *string
	Login          func(ProviderAuthInteraction, *OAuthLoginOptions) (any, error)
	Refresh        func(context.Context, any) (any, error)
	ToAuth         func(any) (any, error)
}

const OAuthRefreshTimeout = 15 * time.Second
