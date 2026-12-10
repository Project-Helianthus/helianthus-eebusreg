package inbound

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestPublisherKeepsPairedAdmissionInternal(t *testing.T) {
	if _, ok := reflect.TypeOf((*Publisher)(nil)).MethodByName("ApplyPaired"); ok {
		t.Fatal("Publisher exposes a separate pairing admission method")
	}
}

func TestApplyPairedHasGodoc(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "publish.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		method, ok := decl.(*ast.FuncDecl)
		if !ok || method.Recv == nil || method.Name.Name != "ApplyPaired" {
			continue
		}
		receiver, ok := method.Recv.List[0].Type.(*ast.Ident)
		if !ok || receiver.Name != "pairedRemote" {
			t.Fatal("ApplyPaired must belong to pairedRemote")
		}
		if method.Doc.Text() == "" {
			t.Fatal("pairedRemote.ApplyPaired needs a declaration comment describing pairing admission")
		}
		return
	}
	t.Fatal("pairedRemote.ApplyPaired declaration is missing")
}

func TestManagedPairingAppliesOnlyToItsObservation(t *testing.T) {
	publisher, err := New(heatingScope("instance.heating"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	reading := rankedReading("producer", "48.5", "notify", 4, 100)
	remote := rankedRemote(reading)
	pairing := eebusfacade.InboundPairing{SKI: remote.SKI, Generation: remote.Generation, Lineage: [32]byte{1}}
	ctx := pairing.Context(context.Background(), nil)
	wrongPeer := otherZone()
	wrongGeneration := remote
	wrongGeneration.Generation++
	for _, remotes := range [][]Remote{{wrongPeer}, {wrongGeneration}, {remote, wrongPeer}} {
		if _, err := publisher.Apply(ctx, session, remotes); err != nil || pairing.Admitted {
			t.Fatalf("mismatched publication: admitted=%t err=%v", pairing.Admitted, err)
		}
	}
	result, err := publisher.Apply(context.Background(), session, nil)
	if err != nil || len(result.Facts) != 0 {
		t.Fatalf("mismatched publication retained facts: %+v, err=%v", result.Facts, err)
	}
	result, err = publisher.Apply(ctx, session, []Remote{remote})
	if err != nil || !pairing.Admitted || !factByPriority(result, PriorityProducer).Authoritative {
		t.Fatalf("matching publication: admitted=%t facts=%+v err=%v", pairing.Admitted, result.Facts, err)
	}
}
