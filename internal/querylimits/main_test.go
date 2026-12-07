package querylimits_test

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain runs every test in the package under goleak: the querier puts a
// query_timeout deadline on each store read, and each deadline must not
// outlive its call.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, leakIgnores()...)
}

func leakIgnores() []goleak.Option {
	// The bce-sdk-go logger goroutine is started in the package's init and
	// lives for the process; it is not runakefli's to stop.
	return []goleak.Option{
		goleak.IgnoreTopFunction("github.com/baidubce/bce-sdk-go/util/log.NewLogger.func1"),
	}
}
