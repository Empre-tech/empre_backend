package services

import (
	"testing"

	"gorm.io/gorm/clause"

	"empre_backend/internal/database"
	"empre_backend/internal/models"
)

// TestFillEmptyHours corre la migración contra PostgreSQL de verdad (2026-12-12: un nombre de columna equivocado,
// is_24h en vez de is24h, tumbó el arranque del servidor).
func TestFillEmptyHours(t *testing.T) {
	db := openTestDB(t, false)
	owner := newUser(t, db)
	cat := models.Category{Name: "Moda"}
	if err := db.Create(&cat).Error; err != nil {
		t.Fatal(err)
	}
	ent := models.Entity{OwnerID: owner, Name: "Tailored", CategoryID: cat.ID}
	if err := db.Omit(clause.Associations).Create(&ent).Error; err != nil {
		t.Fatal(err)
	}
	rows := []models.BusinessHour{
		{EntityID: ent.ID, Weekday: 1, CloseTime: "18:00"},
		{EntityID: ent.ID, Weekday: 2, Is24h: true},
		{EntityID: ent.ID, Weekday: 3, Closed: true},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.FillEmptyHours(db); err != nil {
		t.Fatalf("la migración no debe fallar: %v", err)
	}
	var got []models.BusinessHour
	db.Where("entity_id = ?", ent.ID).Order("weekday").Find(&got)
	if got[0].OpenTime != models.DefaultOpenTime || got[0].CloseTime != "18:00" {
		t.Fatalf("día abierto sin hora de abrir: %+v", got[0])
	}
	if got[1].OpenTime != "" || got[2].OpenTime != "" {
		t.Fatalf("24 h y cerrado no se tocan: %+v %+v", got[1], got[2])
	}
}
