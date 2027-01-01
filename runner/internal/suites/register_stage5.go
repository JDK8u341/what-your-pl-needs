package suites

// RegisterStage5 registers all 10 Stage 5 challenge suites (#41-#50) into r.
func RegisterStage5(r *Registry) error {
	stage5 := []ChallengeSuite{
		suite41Fswalk(),
		suite42FsSnap(),
		suite43Minibuild(),
		suite44Minish(),
		suite45ProcSupervise(),
		suite46Tarbackup(),
		suite47WalKV(),
		suite48BenchTap(),
		suite49CdcSync(),
		suite50JsonrpcIPC(),
	}
	for _, s := range stage5 {
		if err := r.Add(s); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	if err := RegisterStage5(DefaultRegistry()); err != nil {
		panic("suites: register stage 5: " + err.Error())
	}
}
