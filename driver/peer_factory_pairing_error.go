package driver

type pairingSourceDeclarationError struct {
	cause error
}

func (failure *pairingSourceDeclarationError) Error() string {
	return "declare paired source: " + failure.cause.Error()
}

func (failure *pairingSourceDeclarationError) Unwrap() error { return failure.cause }
