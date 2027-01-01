package fixtures

import _ "embed"

//go:embed csrc/ringbuf_c_helper.c
var RingbufCHelperC []byte

//go:embed csrc/wypn_ffi_fixture.h
var WypnFFIFixtureH []byte

//go:embed csrc/wypn_ffi_fixture.c
var WypnFFIFixtureC []byte
