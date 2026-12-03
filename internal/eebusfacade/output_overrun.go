package eebusfacade

// DHWOverrunObservation identifies a source observation independently of a cut.
type DHWOverrunObservation struct {
	Binding    string
	Epoch      string
	Generation string
	Candidate  string
	Revision   string
	ClockEpoch string
	Symbol     string
	ReceiptNS  uint64
	Live       bool
}
