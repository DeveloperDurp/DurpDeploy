package gitsteps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"durpdeploy/internal/stepdefinition"
)

func Revision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func StepsRevision(steps []stepdefinition.Definition) (string, error) {
	canonical := slices.Clone(steps)
	for i, step := range canonical {
		if step.Ansible != nil {
			cloned := *step.Ansible
			cloned.Normalize()
			canonical[i].Ansible = &cloned
		}
		selectors := slices.Clone(step.AgentSelectors)
		slices.Sort(selectors)
		canonical[i].AgentSelectors = selectors
		canonical[i].RequiresPreviousStaging = stepdefinition.RequiresPreviousStagingPtr(
			step.RequiresStagingFromPrevious(),
		)
	}
	data, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	return Revision(data), nil
}
