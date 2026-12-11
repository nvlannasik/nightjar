package slackapp

import "errors"

var (
	errNoDigest  = errors.New("no digest builder is configured")
	errNoLearner = errors.New("learn is not configured")
)
