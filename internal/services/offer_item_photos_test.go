package services

import (
	"testing"

	"gorm.io/gorm/clause"

	"empre_backend/internal/database"
	"empre_backend/internal/dtos"
	"empre_backend/internal/models"
)

// TestBackfillOfferItemPhotos: las ofertas de antes reciben las fotos de sus productos al arrancar, y la respuesta de
// la oferta las trae por producto (para el collage y la galería, 2026-12-12).
func TestBackfillOfferItemPhotos(t *testing.T) {
	f := newFixture(t, openTestDB(t, false), 0, models.OfferHours, models.RepeatUnlimited)
	svc := models.ServiceItem{EntityID: f.offer.EntityID, Name: "Camiseta blanca", Photos: []string{"m1", "m2"}}
	if err := f.db.Omit(clause.Associations).Create(&svc).Error; err != nil {
		t.Fatal(err)
	}
	sid := svc.ID
	item := models.OfferItem{OfferID: f.offer.ID, ServiceItemID: &sid, Name: svc.Name}
	if err := f.db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.BackfillOfferItemPhotos(f.db); err != nil {
		t.Fatalf("la migración no debe fallar: %v", err)
	}
	if err := database.BackfillOfferItemPhotos(f.db); err != nil {
		t.Fatalf("segunda vez: %v", err)
	}
	var o models.Offer
	if err := f.db.Preload("Items").First(&o, "id = ?", f.offer.ID).Error; err != nil {
		t.Fatal(err)
	}
	resp := dtos.OfferResponseFrom(&o)
	if len(resp.Items) != 1 || len(resp.Items[0].Photos) != 2 || resp.Items[0].Photos[0] != "m1" {
		t.Fatalf("fotos del producto en la oferta: %+v", resp.Items)
	}
}
