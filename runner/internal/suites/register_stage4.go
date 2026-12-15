package suites

// RegisterStage4 registers all 10 Stage 4 challenge suites (#31-#40) into r.
func RegisterStage4(r *Registry) error {
	stage4 := []ChallengeSuite{
		suite31GlobMatch(),
		suite32ThompsonRE(),
		suite33CommonMark(),
		suite34JSONPathEval(),
		suite35MyersDiff(),
		suite36ChronoTZ(),
		suite37DocFmt(),
		suite38DepGraph(),
		suite39PEGParse(),
		suite40AhoFuzzy(),
	}
	for _, s := range stage4 {
		if err := r.Add(s); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	if err := RegisterStage4(DefaultRegistry()); err != nil {
		panic("suites: register stage 4: " + err.Error())
	}
}
