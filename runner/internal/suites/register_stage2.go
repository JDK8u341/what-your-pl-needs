package suites

// RegisterStage2 registers all 10 Stage 2 challenge suites (#11-#20) into r.
func RegisterStage2(r *Registry) error {
	stage2 := []ChallengeSuite{
		suite11JSONCodec(),
		suite12CLISpec(),
		suite13TOMLCfg(),
		suite14JSONPatch(),
		suite15JSONSchema(),
		suite16Mustache(),
		suite17XMLStream(),
		suite18GraphemeFmt(),
		suite19ErrDiag(),
		suite20StructLog(),
	}
	for _, s := range stage2 {
		if err := r.Add(s); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	if err := RegisterStage2(DefaultRegistry()); err != nil {
		panic("suites: register stage 2: " + err.Error())
	}
}
