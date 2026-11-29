package demofail

import "testing"

func TestDemoFail(t *testing.T) { t.Fatal("deliberate failure") }
