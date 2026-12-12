package services

import (
	"testing"

	"gorm.io/gorm/clause"

	"empre_backend/internal/models"
)

// TestClaim_UnlimitedByDefault (2026-12-12): sin límite de cupos, de distancia ni por persona. Se reclama desde lejos,
// la misma persona puede volver a reclamarla después de canjearla, pero con un solo QR abierto a la vez.
func TestClaim_UnlimitedByDefault(t *testing.T) {
	f := newFixture(t, openTestDB(t, true), models.UnlimitedSlots, models.OfferHours, models.RepeatUnlimited)
	if err := f.db.Model(f.offer).Omit(clause.Associations).Update("radius_meters", models.NoRadius).Error; err != nil {
		t.Fatal(err)
	}
	user := newUser(t, f.db)

	// Desde Bogotá (el negocio está en Cartagena): sin límite de distancia.
	res, err := f.svc.Claim(f.offer.ID, user, 4.65, -74.06)
	if err != nil {
		t.Fatalf("reclamar sin límites: %v", err)
	}
	if _, err := f.svc.Claim(f.offer.ID, user, 0, 0); err == nil {
		t.Fatal("con un QR abierto no debe dejar reclamar otro")
	}
	if _, err := f.svc.RedeemByToken(res.Claim.Token, f.ownerID, "test"); err != nil {
		t.Fatalf("canjear: %v", err)
	}
	if _, err := f.svc.Claim(f.offer.ID, user, 0, 0); err != nil {
		t.Fatalf("sin límite por persona debe dejar reclamar de nuevo: %v", err)
	}
	if f.offer.HasSlotLimit() {
		t.Fatal("0 cupos es sin límite")
	}
}
