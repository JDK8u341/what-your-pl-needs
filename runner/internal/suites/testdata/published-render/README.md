# Fixed image references for the published quality gates

The four lossless PNGs were rendered from the deterministic stress scenes in
`s82MakeStress` (50/500 paths) and `s83MakeStress` (3,000/30,000 triangles)
by the unmodified Go reference at `9437e9c60bcd020aa2376442ff277defc5b189c2`.
Ray scenes use 320×240, one sample, seed 42. Raster scenes use their intrinsic
512×512 size. Only decoded pixel quality is scored, never compressed PNG bytes.

Keep these inputs and golds versioned together. Candidate output must not
generate or modify its own gold during evaluation. Intentional scene changes
require independent review of the newly rendered images.
