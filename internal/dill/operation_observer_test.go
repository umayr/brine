package dill

type testObserver struct {
	start  func() error
	finish func(OperationInvocation) error
}

func (o testObserver) Started() error                       { return o.start() }
func (o testObserver) Terminal(v OperationInvocation) error { return o.finish(v) }
