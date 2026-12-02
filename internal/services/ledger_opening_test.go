package services

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestOpeningDebt: una deuda de antes de Empre va al servidor, suma al saldo sin fecha, no se duplica al reenviarla,
// se junta con el cliente del mismo nombre y, cuando la pagan, el saldo baja pero ese pago no cuenta como plata que entró.
func TestOpeningDebt(t *testing.T) {
	_, svc, owner, other, ent := ledgerFixture(t)

	id := uuid.New()
	pb, isNew, err := svc.AddOpeningDebt(owner.ID, ent.ID, OpeningDebtInput{ClientID: id, Kind: "customer", Name: "José Pérez", Amount: 50000})
	if err != nil || !isNew || pb.Balance != 50000 || !pb.Undated || pb.OldestAt != nil {
		t.Fatalf("nueva: %+v %v %v", pb, isNew, err)
	}
	if again, isNew, err := svc.AddOpeningDebt(owner.ID, ent.ID, OpeningDebtInput{ClientID: id, Kind: "customer", Name: "José Pérez", Amount: 50000}); err != nil || isNew || again.Balance != 50000 {
		t.Fatalf("reenviar no suma dos veces: %+v %v %v", again, isNew, err)
	}
	more, _, err := svc.AddOpeningDebt(owner.ID, ent.ID, OpeningDebtInput{ClientID: uuid.New(), Kind: "customer", Name: "jose perez", Phone: "3001234567", Amount: 20000})
	if err != nil || more.ID != pb.ID || more.Balance != 70000 || more.Phone != "3001234567" {
		t.Fatalf("mismo cliente: %+v %v", more, err)
	}
	if _, _, err := svc.AddOpeningDebt(other.ID, ent.ID, OpeningDebtInput{ClientID: uuid.New(), Name: "X", Amount: 1000}); err == nil {
		t.Fatal("otro usuario no puede anotar deudas en este negocio")
	}
	if _, _, err := svc.AddOpeningDebt(owner.ID, ent.ID, OpeningDebtInput{ClientID: uuid.New(), Name: "Y", Amount: 0}); !isInvalid(err) {
		t.Fatalf("monto cero: %v", err)
	}

	owing, _ := svc.ListParties(owner.ID, ent.ID, "customer", true)
	if len(owing) != 1 || owing[0].Balance != 70000 || !owing[0].Undated {
		t.Fatalf("en Te deben: %+v", owing)
	}

	// No se puede abonar más de lo que debe; pagar todo lo saca de la lista y cuenta como plata que entró.
	if _, _, err := svc.CreatePayment(owner.ID, ent.ID, PaymentInput{ClientID: uuid.New(), PartyID: pb.ID, Amount: 80000, Method: "cash"}); !isInvalid(err) {
		t.Fatalf("abono de más: %v", err)
	}
	if _, _, err := svc.CreatePayment(owner.ID, ent.ID, PaymentInput{ClientID: uuid.New(), PartyID: pb.ID, Amount: 70000, Method: "cash"}); err != nil {
		t.Fatal(err)
	}
	owing, _ = svc.ListParties(owner.ID, ent.ID, "customer", true)
	if len(owing) != 0 {
		t.Fatalf("pagó todo: %+v", owing)
	}
	sum, err := svc.Summary(owner.ID, ent.ID, "day", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sum.DebtsCollected != 0 || sum.CashIn != 0 {
		t.Fatalf("lo pagado de una deuda de antes de Empre no cuenta como plata que entró: %+v", sum)
	}

	// Un fiado nuevo después: su pago sí cuenta; lo de antes no.
	total := 30000
	if _, _, err := svc.CreateSale(owner.ID, ent.ID, SaleInput{ClientID: uuid.New(), Total: &total, Method: "credit", PartyID: &pb.ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.CreatePayment(owner.ID, ent.ID, PaymentInput{ClientID: uuid.New(), PartyID: pb.ID, Amount: 30000, Method: "cash"}); err != nil {
		t.Fatal(err)
	}
	sum, _ = svc.Summary(owner.ID, ent.ID, "day", time.Now())
	if sum.DebtsCollected != 30000 {
		t.Fatalf("el pago del fiado nuevo sí cuenta: %+v", sum)
	}
}
