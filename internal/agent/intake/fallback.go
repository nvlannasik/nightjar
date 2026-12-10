package intake

import "context"

// ThreadClusterFallback is loop.Deps.ThreadClusterFallback over the incident row: past the
// conversation's TTL an alert thread still has its incident, whose cluster (NULL read as the local one)
// is the thread's. A lookup error or no row is no answer.
func ThreadClusterFallback(s interface {
	ThreadCluster(ctx context.Context, threadTs string) (string, error)
}) func(ctx context.Context, threadID string) (string, bool) {
	return func(ctx context.Context, threadID string) (string, bool) {
		name, err := s.ThreadCluster(ctx, threadID)
		return name, err == nil && name != ""
	}
}
