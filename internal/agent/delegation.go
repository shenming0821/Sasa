package agent

import "context"

type ThreadLaunch struct {
	MCPURL           string
	MCPAuthorization string
	Instructions     string
	Delegated        bool
	ReadOnly         bool
}

type threadLaunchKey struct{}

func WithThreadLaunch(ctx context.Context, launch ThreadLaunch) context.Context {
	if launch == (ThreadLaunch{}) {
		return ctx
	}
	return context.WithValue(ctx, threadLaunchKey{}, launch)
}

func ThreadLaunchFrom(ctx context.Context) ThreadLaunch {
	launch, _ := ctx.Value(threadLaunchKey{}).(ThreadLaunch)
	return launch
}
