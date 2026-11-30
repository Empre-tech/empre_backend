package services

import (
	"testing"

	"empre_backend/internal/models"

	"github.com/google/uuid"
)

// Pedidos bajo encargo: se juntan los pedidos de varios clientes, se le pide al proveedor, llega y se entrega.
func TestOrders(t *testing.T) {
	db, svc, owner, other, ent := ledgerFixture(t)
	nike := stockProduct(t, db, ent, "Nike Air Max", 420_000)

	sup, _, err := svc.CreateParty(owner.ID, ent.ID, PartyInput{ClientID: uuid.New(), Kind: models.PartySupplier, Name: "Distribuidora Medellín", Phone: "3001234567"})
	if err != nil {
		t.Fatal(err)
	}
	cust, _, err := svc.CreateParty(owner.ID, ent.ID, PartyInput{ClientID: uuid.New(), Kind: models.PartyCustomer, Name: "Juana"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.CreateOrder(other.ID, ent.ID, OrderInput{ID: uuid.New()}); err == nil {
		t.Fatal("otro usuario no puede")
	}
	if _, err := svc.CreateOrder(owner.ID, ent.ID, OrderInput{ID: uuid.New(), SupplierID: &cust.ID}); !isInvalid(err) {
		t.Fatal("un cliente no es proveedor")
	}
	id := uuid.New()
	o, err := svc.CreateOrder(owner.ID, ent.ID, OrderInput{ID: id, SupplierID: &sup.ID})
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.CreateOrder(owner.ID, ent.ID, OrderInput{ID: id})
	if err != nil || again.Number != o.Number || o.Number != 1 {
		t.Fatalf("idempotente y numerado: %v %d %d", err, again.Number, o.Number)
	}
	second, err := svc.CreateOrder(owner.ID, ent.ID, OrderInput{ID: uuid.New()})
	if err != nil || second.Number != 2 {
		t.Fatalf("segundo pedido: %v %d", err, second.Number)
	}

	sent := models.OrderSent
	if _, err := svc.UpdateOrder(owner.ID, ent.ID, id, OrderUpdate{Status: &sent}); !isInvalid(err) {
		t.Fatal("un pedido vacío no se envía")
	}

	l1, l2, l3 := uuid.New(), uuid.New(), uuid.New()
	lines := []OrderLineInput{
		{ID: l1, ItemID: &nike.ID, Qty: 2, PartyID: &cust.ID},
		{ID: l2, Name: "Gorra Puma", Qty: 1, UnitPrice: ip(50_000), PartyName: "Carlos", PartyPhone: "3015550000"},
		{ID: l3, ItemID: &nike.ID, Qty: 1, PartyName: "juana"},
	}
	for i := 0; i < 2; i++ {
		if o, err = svc.AddOrderLines(owner.ID, ent.ID, id, lines); err != nil {
			t.Fatal(err)
		}
	}
	if len(o.Lines) != 3 || o.Units != 4 || o.Customers != 2 || o.Total != 3*420_000+50_000 || o.Pending != 3 {
		t.Fatalf("renglones: %d u%v c%d t%d p%d", len(o.Lines), o.Units, o.Customers, o.Total, o.Pending)
	}
	if o.Lines[0].Name != "Nike Air Max" || o.Lines[2].PartyID == nil || *o.Lines[2].PartyID != cust.ID {
		t.Fatalf("nombre del catálogo y cliente con el mismo nombre: %+v", o.Lines)
	}
	if o.Supplier == nil || o.Supplier.Phone != "3001234567" {
		t.Fatalf("proveedor: %+v", o.Supplier)
	}

	if o, err = svc.UpdateOrder(owner.ID, ent.ID, id, OrderUpdate{Status: &sent}); err != nil || o.SentAt == nil {
		t.Fatalf("enviado: %v", err)
	}
	received := models.OrderReceived
	if o, err = svc.UpdateOrder(owner.ID, ent.ID, id, OrderUpdate{Status: &received}); err != nil || o.ReceivedAt == nil {
		t.Fatalf("recibido: %v", err)
	}
	yes := true
	for _, l := range []uuid.UUID{l1, l2} {
		if o, err = svc.UpdateOrderLine(owner.ID, ent.ID, id, l, OrderLineUpdate{Delivered: &yes}); err != nil {
			t.Fatal(err)
		}
	}
	if o.Status != models.OrderReceived || o.Pending != 1 {
		t.Fatalf("falta uno: %s %d", o.Status, o.Pending)
	}
	if o, err = svc.UpdateOrderLine(owner.ID, ent.ID, id, l3, OrderLineUpdate{Delivered: &yes}); err != nil || o.Status != models.OrderDone || o.ClosedAt == nil {
		t.Fatalf("todo entregado cierra el pedido: %v %s", err, o.Status)
	}
	if _, err := svc.AddOrderLines(owner.ID, ent.ID, id, []OrderLineInput{{ID: uuid.New(), Name: "x", Qty: 1}}); !isInvalid(err) {
		t.Fatal("un pedido cerrado no recibe más")
	}

	active, err := svc.ListOrders(owner.ID, ent.ID, false)
	if err != nil || len(active) != 1 || active[0].Number != 2 {
		t.Fatalf("activos: %v %d", err, len(active))
	}
	hist, err := svc.ListOrders(owner.ID, ent.ID, true)
	if err != nil || len(hist) != 1 || hist[0].ID != id {
		t.Fatalf("historial: %v %d", err, len(hist))
	}

	// Quitar un renglón de un pedido abierto.
	o2, err := svc.AddOrderLines(owner.ID, ent.ID, second.ID, []OrderLineInput{{ID: uuid.New(), Name: "Medias", Qty: 3}})
	if err != nil {
		t.Fatal(err)
	}
	if o2, err = svc.RemoveOrderLine(owner.ID, ent.ID, second.ID, o2.Lines[0].ID); err != nil || len(o2.Lines) != 0 {
		t.Fatalf("quitar: %v %d", err, len(o2.Lines))
	}
}
