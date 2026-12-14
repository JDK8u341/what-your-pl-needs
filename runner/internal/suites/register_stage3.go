package suites

// RegisterStage3 registers all 10 Stage 3 challenge suites (#21-#30) into r.
func RegisterStage3(r *Registry) error {
	stage3 := []ChallengeSuite{
		suite21BinCodec(),
		suite22Checksum(),
		suite23SHAHMAC(),
		suite24CBORCodec(),
		suite25TarArch(),
		suite26BitpackCodec(),
		suite27GzipDeflate(),
		suite28PNGCodec(),
		suite29BigIntMod(),
		suite30AEADBox(),
	}
	for _, s := range stage3 {
		if err := r.Add(s); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	if err := RegisterStage3(DefaultRegistry()); err != nil {
		panic("suites: register stage 3: " + err.Error())
	}
}
