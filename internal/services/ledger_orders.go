package services

import (
	"errors"
	"math"
	"time"

	"empre_backend/internal/ledger"
	"empre_backend/internal/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ---------- pedidos bajo encargo (2026-11-29) ----------

const (
	maxActiveOrders = 100
	maxOrderLines   = 300
	maxOrderQty     = 100000
)

// OrderView es un pedido con sus cuentas: cuántas unidades, para cuántos clientes, cuánto suma y cuánto falta entregar.
type OrderView struct {
	models.Order
	Units     float64 `json:"units"`
	Customers int     `json:"customers"`
	Total     int     `json:"total"`
	Pending   int     `json:"pending"`
}

func orderView(o models.Order) OrderView {
	v := OrderView{Order: o}
	people := map[string]bool{}
	for _, l := range o.Lines {
		v.Units += l.Qty
		if l.UnitPrice != nil {
			v.Total += int(math.Round(l.Qty * float64(*l.UnitPrice)))
		}
		if !l.Delivered {
			v.Pending++
		}
		key := ""
		if l.PartyID != nil {
			key = l.PartyID.String()
		}
		people[key] = true
	}
	delete(people, "")
	v.Customers = len(people)
	return v
}

// OrderInput crea un pedido. ID lo genera la app: repetir con el mismo id devuelve el mismo pedido.
type OrderInput struct {
	ID         uuid.UUID  `json:"id"`
	Title      string     `json:"title"`
	SupplierID *uuid.UUID `json:"supplier_id"`
	Note       string     `json:"note"`
}

// OrderUpdate cambia un pedido. Los campos nulos no se tocan; ClearSupplier quita el proveedor.
type OrderUpdate struct {
	Title         *string    `json:"title"`
	SupplierID    *uuid.UUID `json:"supplier_id"`
	ClearSupplier bool       `json:"clear_supplier"`
	Note          *string    `json:"note"`
	Status        *string    `json:"status"`
}

// OrderLineInput es un renglón: un producto del catálogo (ItemID) o escrito (Name), cuántos y para quién. El cliente
// puede ser uno que ya existe (PartyID) o uno nuevo (PartyName y PartyPhone).
type OrderLineInput struct {
	ID         uuid.UUID  `json:"id"`
	ItemID     *uuid.UUID `json:"item_id"`
	Name       string     `json:"name"`
	Qty        float64    `json:"qty"`
	UnitPrice  *int       `json:"unit_price"`
	PartyID    *uuid.UUID `json:"party_id"`
	PartyName  string     `json:"party_name"`
	PartyPhone string     `json:"party_phone"`
	Note       string     `json:"note"`
}

// OrderLineUpdate cambia un renglón. Los campos nulos no se tocan.
type OrderLineUpdate struct {
	Qty       *float64 `json:"qty"`
	Delivered *bool    `json:"delivered"`
	Note      *string  `json:"note"`
}

func (s *LedgerService) loadOrder(db *gorm.DB, entityID, orderID uuid.UUID) (models.Order, error) {
	var o models.Order
	err := db.Preload("Supplier").
		Preload("Lines", func(db *gorm.DB) *gorm.DB { return db.Order("created_at") }).
		Preload("Lines.Party").
		Where("id = ? AND entity_id = ?", orderID, entityID).First(&o).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return o, ErrLedgerNotFound
	}
	return o, err
}

// GetOrder devuelve un pedido con sus renglones.
func (s *LedgerService) GetOrder(ownerID, entityID, orderID uuid.UUID) (OrderView, error) {
	if err := s.requireOwner(ownerID, entityID); err != nil {
		return OrderView{}, err
	}
	o, err := s.loadOrder(s.db, entityID, orderID)
	if err != nil {
		return OrderView{}, err
	}
	return orderView(o), nil
}

// ListOrders devuelve los pedidos activos (abiertos, pedidos y recibidos) o el historial (entregados y cancelados),
// los más nuevos primero.
func (s *LedgerService) ListOrders(ownerID, entityID uuid.UUID, history bool) ([]OrderView, error) {
	if err := s.requireOwner(ownerID, entityID); err != nil {
		return nil, err
	}
	states := []string{models.OrderOpen, models.OrderSent, models.OrderReceived}
	limit := maxActiveOrders
	if history {
		states = []string{models.OrderDone, models.OrderCancelled}
		limit = 100
	}
	var list []models.Order
	if err := s.db.Preload("Supplier").
		Preload("Lines", func(db *gorm.DB) *gorm.DB { return db.Order("created_at") }).
		Preload("Lines.Party").
		Where("entity_id = ? AND status IN ?", entityID, states).
		Order("created_at DESC").Limit(limit).Find(&list).Error; err != nil {
		return nil, err
	}
	out := make([]OrderView, 0, len(list))
	for _, o := range list {
		out = append(out, orderView(o))
	}
	return out, nil
}

func (s *LedgerService) checkSupplier(entityID uuid.UUID, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	_, err := s.party(entityID, *id, models.PartySupplier)
	return err
}

// CreateOrder abre un pedido con el siguiente número del negocio.
func (s *LedgerService) CreateOrder(ownerID, entityID uuid.UUID, in OrderInput) (OrderView, error) {
	if err := s.requireOwner(ownerID, entityID); err != nil {
		return OrderView{}, err
	}
	if in.ID == uuid.Nil {
		return OrderView{}, &InvalidError{"falta el id del pedido"}
	}
	if o, err := s.loadOrder(s.db, entityID, in.ID); err == nil {
		return orderView(o), nil
	}
	if err := s.checkSupplier(entityID, in.SupplierID); err != nil {
		return OrderView{}, err
	}
	var active int64
	s.db.Model(&models.Order{}).Where("entity_id = ? AND status IN ?", entityID, []string{models.OrderOpen, models.OrderSent, models.OrderReceived}).Count(&active)
	if active >= maxActiveOrders {
		return OrderView{}, &InvalidError{"tienes demasiados pedidos abiertos: cierra o cancela algunos"}
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		err = s.db.Transaction(func(tx *gorm.DB) error {
			var last int
			if err := tx.Model(&models.Order{}).Where("entity_id = ?", entityID).Select("COALESCE(MAX(number), 0)").Scan(&last).Error; err != nil {
				return err
			}
			o := models.Order{ID: in.ID, EntityID: entityID, Number: last + 1, Title: cleanText(in.Title, 60), Status: models.OrderOpen, SupplierID: in.SupplierID, Note: cleanText(in.Note, 200)}
			return tx.Create(&o).Error
		})
		if err == nil {
			break
		}
		// Otro teléfono tomó el mismo número, o el mismo pedido ya se creó: se vuelve a intentar.
		if o, e := s.loadOrder(s.db, entityID, in.ID); e == nil {
			return orderView(o), nil
		}
	}
	if err != nil {
		return OrderView{}, err
	}
	return s.GetOrder(ownerID, entityID, in.ID)
}

// UpdateOrder cambia el título, el proveedor, la nota o el estado. Cada estado guarda cuándo pasó.
func (s *LedgerService) UpdateOrder(ownerID, entityID, orderID uuid.UUID, in OrderUpdate) (OrderView, error) {
	if err := s.requireOwner(ownerID, entityID); err != nil {
		return OrderView{}, err
	}
	o, err := s.loadOrder(s.db, entityID, orderID)
	if err != nil {
		return OrderView{}, err
	}
	upd := map[string]any{}
	if in.Title != nil {
		upd["title"] = cleanText(*in.Title, 60)
	}
	if in.Note != nil {
		upd["note"] = cleanText(*in.Note, 200)
	}
	if in.ClearSupplier {
		upd["supplier_id"] = nil
	} else if in.SupplierID != nil {
		if err := s.checkSupplier(entityID, in.SupplierID); err != nil {
			return OrderView{}, err
		}
		upd["supplier_id"] = *in.SupplierID
	}
	if in.Status != nil && *in.Status != o.Status {
		st := *in.Status
		if !models.ValidOrderStatus(st) {
			return OrderView{}, &InvalidError{"estado de pedido inválido"}
		}
		if (st == models.OrderSent || st == models.OrderReceived || st == models.OrderDone) && len(o.Lines) == 0 {
			return OrderView{}, &InvalidError{"el pedido está vacío: agrega lo que te pidieron"}
		}
		now := time.Now()
		upd["status"] = st
		switch st {
		case models.OrderOpen:
			upd["closed_at"] = nil
		case models.OrderSent:
			upd["sent_at"] = now
			upd["closed_at"] = nil
		case models.OrderReceived:
			upd["received_at"] = now
			if o.SentAt == nil {
				upd["sent_at"] = now
			}
			upd["closed_at"] = nil
		case models.OrderDone, models.OrderCancelled:
			upd["closed_at"] = now
		}
	}
	if len(upd) > 0 {
		if err := s.db.Model(&models.Order{}).Where("id = ? AND entity_id = ?", orderID, entityID).Updates(upd).Error; err != nil {
			return OrderView{}, err
		}
	}
	return s.GetOrder(ownerID, entityID, orderID)
}

func orderClosed(o models.Order) bool {
	return o.Status == models.OrderDone || o.Status == models.OrderCancelled
}

// AddOrderLines agrega renglones a un pedido (idempotente por id de renglón). Un cliente nuevo se crea con su nombre y
// celular; si ya hay uno con ese mismo nombre, se usa ese.
func (s *LedgerService) AddOrderLines(ownerID, entityID, orderID uuid.UUID, lines []OrderLineInput) (OrderView, error) {
	if err := s.requireOwner(ownerID, entityID); err != nil {
		return OrderView{}, err
	}
	o, err := s.loadOrder(s.db, entityID, orderID)
	if err != nil {
		return OrderView{}, err
	}
	if orderClosed(o) {
		return OrderView{}, &InvalidError{"ese pedido ya está cerrado: abre uno nuevo"}
	}
	if len(lines) == 0 {
		return OrderView{}, &InvalidError{"no hay nada para agregar"}
	}
	if len(o.Lines)+len(lines) > maxOrderLines {
		return OrderView{}, &InvalidError{"el pedido tiene demasiados renglones: abre otro"}
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		for _, in := range lines {
			if in.ID == uuid.Nil {
				return &InvalidError{"falta el id del renglón"}
			}
			if in.Qty <= 0 || in.Qty > maxOrderQty {
				return &InvalidError{"la cantidad debe ser mayor que cero"}
			}
			line := models.OrderLine{ID: in.ID, OrderID: orderID, Qty: math.Round(in.Qty*1000) / 1000, Name: cleanText(in.Name, 80), Note: cleanText(in.Note, 120), UnitPrice: in.UnitPrice}
			if in.ItemID != nil {
				var it models.ServiceItem
				if err := tx.Where("id = ? AND entity_id = ?", *in.ItemID, entityID).First(&it).Error; err != nil {
					return &InvalidError{"ese producto no es de este negocio"}
				}
				line.ItemID = &it.ID
				if line.Name == "" {
					line.Name = it.Name
				}
				if line.UnitPrice == nil {
					line.UnitPrice = it.Price
				}
			}
			if line.Name == "" {
				return &InvalidError{"falta qué producto es"}
			}
			if line.UnitPrice != nil && (*line.UnitPrice < 0 || *line.UnitPrice > maxLedgerAmount) {
				return &InvalidError{"precio inválido"}
			}
			switch {
			case in.PartyID != nil:
				if _, err := s.party(entityID, *in.PartyID, ""); err != nil {
					return err
				}
				line.PartyID = in.PartyID
			case cleanText(in.PartyName, 80) != "":
				name := cleanText(in.PartyName, 80)
				var same []models.Party
				tx.Where("entity_id = ? AND kind = ? AND name_key = ?", entityID, models.PartyCustomer, ledger.Normalize(name)).Limit(2).Find(&same)
				if len(same) == 1 {
					line.PartyID = &same[0].ID
				} else {
					p, _, err := s.createParty(tx, entityID, PartyInput{ClientID: uuid.NewSHA1(in.ID, []byte("party")), Kind: models.PartyCustomer, Name: name, Phone: in.PartyPhone})
					if err != nil {
						return err
					}
					line.PartyID = &p.ID
				}
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&line).Error; err != nil {
				return err
			}
		}
		return tx.Model(&models.Order{}).Where("id = ?", orderID).Update("updated_at", time.Now()).Error
	})
	if err != nil {
		return OrderView{}, err
	}
	return s.GetOrder(ownerID, entityID, orderID)
}

// UpdateOrderLine cambia la cantidad, la nota o si ya se entregó. Cuando la mercancía llegó y se entregó todo, el
// pedido queda entregado solo.
func (s *LedgerService) UpdateOrderLine(ownerID, entityID, orderID, lineID uuid.UUID, in OrderLineUpdate) (OrderView, error) {
	if err := s.requireOwner(ownerID, entityID); err != nil {
		return OrderView{}, err
	}
	o, err := s.loadOrder(s.db, entityID, orderID)
	if err != nil {
		return OrderView{}, err
	}
	found := false
	for _, l := range o.Lines {
		if l.ID == lineID {
			found = true
		}
	}
	if !found {
		return OrderView{}, ErrLedgerNotFound
	}
	upd := map[string]any{}
	if in.Qty != nil {
		if *in.Qty <= 0 || *in.Qty > maxOrderQty {
			return OrderView{}, &InvalidError{"la cantidad debe ser mayor que cero"}
		}
		if orderClosed(o) {
			return OrderView{}, &InvalidError{"ese pedido ya está cerrado"}
		}
		upd["qty"] = math.Round(*in.Qty*1000) / 1000
	}
	if in.Note != nil {
		upd["note"] = cleanText(*in.Note, 120)
	}
	if in.Delivered != nil {
		upd["delivered"] = *in.Delivered
	}
	if len(upd) > 0 {
		if err := s.db.Model(&models.OrderLine{}).Where("id = ? AND order_id = ?", lineID, orderID).Updates(upd).Error; err != nil {
			return OrderView{}, err
		}
	}
	if in.Delivered != nil && *in.Delivered && o.Status == models.OrderReceived {
		var pending int64
		s.db.Model(&models.OrderLine{}).Where("order_id = ? AND delivered = false", orderID).Count(&pending)
		if pending == 0 {
			done := models.OrderDone
			return s.UpdateOrder(ownerID, entityID, orderID, OrderUpdate{Status: &done})
		}
	}
	return s.GetOrder(ownerID, entityID, orderID)
}

// RemoveOrderLine quita un renglón de un pedido que no está cerrado.
func (s *LedgerService) RemoveOrderLine(ownerID, entityID, orderID, lineID uuid.UUID) (OrderView, error) {
	if err := s.requireOwner(ownerID, entityID); err != nil {
		return OrderView{}, err
	}
	o, err := s.loadOrder(s.db, entityID, orderID)
	if err != nil {
		return OrderView{}, err
	}
	if orderClosed(o) {
		return OrderView{}, &InvalidError{"ese pedido ya está cerrado"}
	}
	if err := s.db.Where("id = ? AND order_id = ?", lineID, orderID).Delete(&models.OrderLine{}).Error; err != nil {
		return OrderView{}, err
	}
	return s.GetOrder(ownerID, entityID, orderID)
}
