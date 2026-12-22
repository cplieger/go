// Strict global fast-check defaults, loaded through vitest setupFiles.
//
// numRuns 1000: a property that needs another budget sets its own.
// verbose VeryVerbose: a failure also prints every run as a status tree.
// No wall-clock interrupt: a property's budget is its run count, so a loaded
// host slows a run instead of failing it with no counter-example; vitest fails
// a property that runs past its timeout.
// endOnFailure false: a failure is shrunk, as far as its arbitraries'
// shrinkers reach, before it is reported.

import * as fc from "fast-check";

fc.configureGlobal({
  numRuns: 1000,
  verbose: fc.VerbosityLevel.VeryVerbose,
  endOnFailure: false,
});
