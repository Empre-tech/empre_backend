package services

import (
	"log"

	"empre_backend/internal/models"

	"gorm.io/gorm"
)

// SeedZones siembra las zonas de las ciudades que aún no tienen ninguna (2026-12-02: antes solo Santa Marta y solo
// con la tabla vacía). Son círculos aproximados alrededor de barrios conocidos; el equipo los ajusta o añade en la base
// de datos (son datos, no código). Una ciudad que ya tiene zonas no se toca, así que las correcciones a mano se quedan.
// Una ciudad sin zonas sigue funcionando: solo no muestra «Explora por zona».
func SeedZones(db *gorm.DB) error {
	var have []string
	if err := db.Model(&models.Zone{}).Distinct("city").Pluck("city", &have).Error; err != nil {
		return err
	}
	var add []models.Zone
	for _, z := range seedZones {
		taken := false
		for _, c := range have {
			if SameCity(c, z.City) {
				taken = true
				break
			}
		}
		if !taken {
			z.Active = true
			add = append(add, z)
		}
	}
	if len(add) == 0 {
		return nil
	}
	if err := db.Create(&add).Error; err != nil {
		return err
	}
	log.Printf("Zonas sembradas: %d", len(add))
	return nil
}

// seedZones: barrios con nombre conocido en las ciudades principales. Centro aproximado y radio en metros.
var seedZones = []models.Zone{
	{City: "Santa Marta", Name: "Centro Histórico", Latitude: 11.2408, Longitude: -74.2110, RadiusM: 1200},
	{City: "Santa Marta", Name: "El Rodadero", Latitude: 11.2058, Longitude: -74.2271, RadiusM: 1500},
	{City: "Santa Marta", Name: "Taganga", Latitude: 11.2686, Longitude: -74.1917, RadiusM: 1200},

	{City: "Cartagena", Name: "Centro Histórico", Latitude: 10.4236, Longitude: -75.5505, RadiusM: 700},
	{City: "Cartagena", Name: "Getsemaní", Latitude: 10.4205, Longitude: -75.5462, RadiusM: 500},
	{City: "Cartagena", Name: "Bocagrande", Latitude: 10.3995, Longitude: -75.5560, RadiusM: 900},
	{City: "Cartagena", Name: "Castillogrande", Latitude: 10.3915, Longitude: -75.5520, RadiusM: 600},
	{City: "Cartagena", Name: "Manga", Latitude: 10.4120, Longitude: -75.5380, RadiusM: 800},
	{City: "Cartagena", Name: "Pie de la Popa", Latitude: 10.4190, Longitude: -75.5320, RadiusM: 700},
	{City: "Cartagena", Name: "Crespo", Latitude: 10.4440, Longitude: -75.5170, RadiusM: 900},

	{City: "Barranquilla", Name: "Centro", Latitude: 10.9800, Longitude: -74.7790, RadiusM: 1000},
	{City: "Barranquilla", Name: "El Prado", Latitude: 10.9935, Longitude: -74.7950, RadiusM: 1000},
	{City: "Barranquilla", Name: "Alto Prado", Latitude: 11.0040, Longitude: -74.8070, RadiusM: 900},
	{City: "Barranquilla", Name: "Riomar", Latitude: 11.0150, Longitude: -74.8250, RadiusM: 1500},

	{City: "Bogotá", Name: "La Candelaria", Latitude: 4.5970, Longitude: -74.0720, RadiusM: 1000},
	{City: "Bogotá", Name: "Teusaquillo", Latitude: 4.6320, Longitude: -74.0750, RadiusM: 1300},
	{City: "Bogotá", Name: "Chapinero", Latitude: 4.6450, Longitude: -74.0630, RadiusM: 1500},
	{City: "Bogotá", Name: "Zona T", Latitude: 4.6670, Longitude: -74.0530, RadiusM: 800},
	{City: "Bogotá", Name: "Parque 93", Latitude: 4.6770, Longitude: -74.0480, RadiusM: 600},
	{City: "Bogotá", Name: "Usaquén", Latitude: 4.6950, Longitude: -74.0300, RadiusM: 1200},

	{City: "Medellín", Name: "Centro", Latitude: 6.2490, Longitude: -75.5680, RadiusM: 1200},
	{City: "Medellín", Name: "El Poblado", Latitude: 6.2090, Longitude: -75.5670, RadiusM: 1500},
	{City: "Medellín", Name: "Laureles", Latitude: 6.2440, Longitude: -75.5920, RadiusM: 1300},

	{City: "Cali", Name: "Granada", Latitude: 3.4590, Longitude: -76.5320, RadiusM: 800},
	{City: "Cali", Name: "El Peñón", Latitude: 3.4520, Longitude: -76.5440, RadiusM: 600},
	{City: "Cali", Name: "San Antonio", Latitude: 3.4480, Longitude: -76.5390, RadiusM: 600},
	{City: "Cali", Name: "San Fernando", Latitude: 3.4350, Longitude: -76.5420, RadiusM: 800},
	{City: "Cali", Name: "Ciudad Jardín", Latitude: 3.3650, Longitude: -76.5330, RadiusM: 1300},
}

// MigrateEntityZones asigna zone_id a los negocios que aún no tienen. Idempotente.
func MigrateEntityZones(db *gorm.DB) error {
	zones, err := NewZoneService(db).List("")
	if err != nil || len(zones) == 0 {
		return err
	}
	var entities []models.Entity
	if err := db.Select("id", "latitude", "longitude").
		Where("latitude <> 0 AND longitude <> 0 AND zone_id IS NULL").Find(&entities).Error; err != nil {
		return err
	}
	for _, e := range entities {
		z := NearestZone(zones, e.Latitude, e.Longitude)
		if z == nil {
			continue
		}
		if err := db.Model(&models.Entity{}).Where("id = ?", e.ID).Update("zone_id", z.ID).Error; err != nil {
			return err
		}
	}
	return nil
}
