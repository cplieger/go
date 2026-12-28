//go:build !race

package process

// Raced says that this program was built with the race detector, which maps far more memory than any bound allows.
const Raced = false
