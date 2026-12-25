package runner

import "durpdeploy/internal/logscrub"

type Scrubber = logscrub.Scrubber

func NewScrubber(secrets []string, patterns ...string) *Scrubber {
	return logscrub.New(secrets, patterns...)
}
