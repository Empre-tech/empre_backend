package models

import (
	"time"

	"github.com/google/uuid"
)

// Pedidos bajo encargo (2026-11-29). El negocio no tiene la mercancía: va anotando lo que le piden sus clientes y,
// cuando junta varios, le compra al proveedor. Un pedido tiene renglones (qué, cuántos y para quién) y un proveedor.
const (
	OrderOpen      = "open"      // juntando lo que piden los clientes
	OrderSent      = "sent"      // ya se le pidió al proveedor
	OrderReceived  = "received"  // llegó la mercancía; se va entregando a cada cliente
	OrderDone      = "done"      // todo entregado
	OrderCancelled = "cancelled" // no se hizo
)

func ValidOrderStatus(s string) bool {
	switch s {
	case OrderOpen, OrderSent, OrderReceived, OrderDone, OrderCancelled:
		return true
	}
	return false
}

// Order es un pedido al proveedor. ID lo genera la app (idempotente). Number es el consecutivo del negocio («Pedido 12»).
type Order struct {
	ID         uuid.UUID  `gorm:"type:uuid;primaryKey" json:"id"`
	EntityID   uuid.UUID  `gorm:"type:uuid;not null;index:idx_orders_entity_status,priority:1;uniqueIndex:uniq_orders_number,priority:1" json:"entity_id"`
	Number     int        `gorm:"not null;uniqueIndex:uniq_orders_number,priority:2" json:"number"`
	Title      string     `gorm:"size:60;not null;default:''" json:"title"`
	Status     string     `gorm:"type:varchar(10);not null;default:'open';index:idx_orders_entity_status,priority:2" json:"status"`
	SupplierID *uuid.UUID `gorm:"type:uuid;index" json:"supplier_id,omitempty"`
	Supplier   *Party     `gorm:"foreignKey:SupplierID" json:"supplier,omitempty"`
	Note       string     `gorm:"size:200;not null;default:''" json:"note"`
	SentAt     *time.Time `json:"sent_at,omitempty"`
	ReceivedAt *time.Time `json:"received_at,omitempty"`
	ClosedAt   *time.Time `json:"closed_at,omitempty"`

	Lines     []OrderLine `gorm:"foreignKey:OrderID" json:"lines"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

func (Order) TableName() string { return "orders" }

// OrderLine es lo que pidió un cliente: un producto (del catálogo o escrito), cuántos y para quién.
type OrderLine struct {
	ID        uuid.UUID  `gorm:"type:uuid;primaryKey" json:"id"`
	OrderID   uuid.UUID  `gorm:"type:uuid;not null;index" json:"order_id"`
	ItemID    *uuid.UUID `gorm:"type:uuid" json:"item_id,omitempty"`
	Name      string     `gorm:"size:80;not null" json:"name"`
	Qty       float64    `gorm:"type:numeric(12,3);not null" json:"qty"`
	UnitPrice *int       `json:"unit_price,omitempty"`
	PartyID   *uuid.UUID `gorm:"type:uuid;index" json:"party_id,omitempty"`
	Party     *Party     `gorm:"foreignKey:PartyID" json:"party,omitempty"`
	Note      string     `gorm:"size:120;not null;default:''" json:"note"`
	Delivered bool       `gorm:"not null;default:false" json:"delivered"`
	CreatedAt time.Time  `json:"created_at"`
}

func (OrderLine) TableName() string { return "order_lines" }
