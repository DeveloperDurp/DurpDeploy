package artifact

type terraformActions struct {
	list         []string
	counts       GateReview
	valid        bool
	omitted      bool
	elementCount int
	sawNonString bool
	sawChange    bool
	sawUnknown   bool
}

func (s *reviewJSON) actions(details bool) (terraformActions, error) {
	result := terraformActions{valid: true}
	if err := s.space(); err != nil {
		return result, err
	}
	b, _ := s.peek()
	if b == 'n' {
		result.sawNonString = true
		return result, s.literal("null")
	}
	if details && b == '[' {
		result.list = make([]string, 0)
	}
	err := s.array(func() error {
		result.elementCount++
		if err := s.space(); err != nil {
			return err
		}
		if pb, _ := s.peek(); pb == 'n' {
			result.sawNonString = true
			result.valid = false
			return s.literal("null")
		}
		var action string
		if err := s.version(&action); err != nil {
			return err
		}
		switch action {
		case "create":
			result.counts.Create++
			result.sawChange = true
		case "update":
			result.counts.Update++
			result.sawChange = true
		case "delete":
			result.counts.Delete++
			result.sawChange = true
		case "read":
			result.counts.Read++
			result.sawChange = true
		case "forget":
			result.sawChange = true
			result.valid = false
		case "no-op":
		default:
			result.sawUnknown = true
			result.valid = false
		}
		if details {
			if len(result.list) < 16 {
				result.list = append(result.list, action)
			} else {
				result.omitted = true
			}
		}
		return nil
	})
	return result, err
}
