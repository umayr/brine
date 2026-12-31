package auth

import (
	"context"
	"fmt"
)

// TokenActsAs says in words what the token behind ctx's request may do, for the
// token's own holder. It is "" for a request that no token sent. It decides
// nothing.
func TokenActsAs(ctx context.Context) string {
	info, ok := ctx.Value(ctxKey{}).(requestInfo)
	switch {
	case !ok || info.method != "bearer":
		return ""
	case info.limit != nil:
		stacks := "all stacks"
		if chosen, bound := Bounds(ctx); bound {
			stacks = fmt.Sprintf("%d stacks", len(chosen))
			if len(chosen) == 1 {
				stacks = "1 stack"
			}
		}
		return "limited token, " + info.limit.Right.String() + " on " + stacks
	case info.held != nil:
		return "limited to its person's stacks"
	case info.raised != nil:
		return info.role.String() + ", more on some stacks"
	}
	return info.role.String()
}
