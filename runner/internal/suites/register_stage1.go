package suites

// RegisterStage1 registers all 10 Stage 1 challenge suites (#01-#10) into r.
func RegisterStage1(r *Registry) error {
	stage1 := []ChallengeSuite{
		suite01MiniNL(),
		suite02UTF8Check(),
		suite03EnvSubst(),
		suite04HeadTail(),
		suite05FreqCount(),
		suite06MultiSort(),
		suite07PathUtil(),
		suite08CSVKit(),
		suite09StatCalc(),
		suite10TapCheck(),
	}
	for _, s := range stage1 {
		if err := r.Add(s); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	if err := RegisterStage1(DefaultRegistry()); err != nil {
		panic("suites: register stage 1: " + err.Error())
	}
}
