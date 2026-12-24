package keylock

import "testing"

func TestGateSeesThis(t *testing.T) { var x int; x = 1; x = 2; _ = x }
