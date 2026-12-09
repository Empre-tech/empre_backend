package handlers

import (
	"empre_backend/internal/dtos"
	"empre_backend/internal/ledger"
	"empre_backend/internal/models"
	"empre_backend/internal/services"
	"empre_backend/pkg/utils"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// PaginationMeta contains metadata for paginated responses
type PaginationMeta struct {
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// EntityPaginatedResponse is the top-level response for paginated entity queries
type EntityPaginatedResponse struct {
	Data []models.Entity `json:"data"`
	Meta PaginationMeta  `json:"meta"`
}

type EntityHandler struct {
	Service         *services.EntityService
	MediaService    *services.MediaService
	DB              *gorm.DB
	ReviewService   *services.ReviewService
	FavoriteService *services.FavoriteService
	PushService     *services.PushService
	SignalService   *services.SignalService
	// ProPlans: para el Pro de bienvenida de la beta al crear el primer negocio (puede ser nil).
	ProPlans *services.ProPlanService
}

func NewEntityHandler(
	service *services.EntityService,
	mediaService *services.MediaService,
	db *gorm.DB,
	reviewService *services.ReviewService,
	favoriteService *services.FavoriteService,
	pushService *services.PushService,
	signalService *services.SignalService,
) *EntityHandler {
	return &EntityHandler{
		Service:         service,
		MediaService:    mediaService,
		DB:              db,
		ReviewService:   reviewService,
		FavoriteService: favoriteService,
		PushService:     pushService,
		SignalService:   signalService,
	}
}

type CreateEntityRequest struct {
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
	// Tagline es opcional; en una edición, si no viene, no se toca.
	Tagline *string `json:"tagline"`
	// AttendantName: quién atiende (hasta 40 caracteres); en una edición, si no viene, no se toca.
	AttendantName  *string       `json:"attendant_name"`
	Category       string        `json:"category"`
	SubcategoryIDs []string      `json:"subcategory_ids"`
	Address        string        `json:"address"`
	City           string        `json:"city"`
	ContactInfo    string        `json:"contact_info"`
	Latitude       float64       `json:"latitude"`
	Longitude      float64       `json:"longitude"`
	ProfileMediaID *uuid.UUID    `json:"profile_media_id"`
	BannerMediaID  *uuid.UUID    `json:"banner_media_id"`
	Gallery        []string      `json:"gallery"` // List of Media IDs (UUIDs)
	ServiceMode    string        `json:"service_mode"`
	Hours          []HourRequest `json:"hours"`
	// BusinessProfile: «¿Qué vendes principalmente?». Vacío = el que sugiere la categoría (o no tocarlo al editar).
	BusinessProfile string `json:"business_profile"`
}

// HourRequest is one weekday's schedule in a create/update request.
type HourRequest struct {
	Weekday   int    `json:"weekday"`
	Closed    bool   `json:"closed"`
	Is24h     bool   `json:"is_24h"`
	OpenTime  string `json:"open_time"`
	CloseTime string `json:"close_time"`
}

// hoursFromRequest converts request rows to models, silently skipping any
// with an out-of-range weekday (mirrors how invalid Gallery/Subcategory ids
// are handled elsewhere in this file).
func hoursFromRequest(rows []HourRequest) []models.BusinessHour {
	out := make([]models.BusinessHour, 0, len(rows))
	for _, r := range rows {
		if r.Weekday < 0 || r.Weekday > 6 {
			continue
		}
		openT, closeT := strings.TrimSpace(r.OpenTime), strings.TrimSpace(r.CloseTime)
		// Un día abierto sin hora de abrir o de cerrar es lo que la app mostraba por defecto (8:00 a 18:00) sin
		// guardarlo (2026-12-09): un negocio con «abre ?, cierra 18:00» salía siempre como cerrado.
		if !r.Closed && !r.Is24h {
			if openT == "" {
				openT = models.DefaultOpenTime
			}
			if closeT == "" {
				closeT = models.DefaultCloseTime
			}
		}
		out = append(out, models.BusinessHour{
			Weekday:   r.Weekday,
			Closed:    r.Closed,
			Is24h:     r.Is24h,
			OpenTime:  openT,
			CloseTime: closeT,
		})
	}
	return out
}

// hourDTOs converts stored schedule rows to their response shape.
func hourDTOs(hours []models.BusinessHour) []dtos.HourResponse {
	out := make([]dtos.HourResponse, 0, len(hours))
	for _, h := range hours {
		out = append(out, dtos.HourResponse{
			Weekday:   h.Weekday,
			Closed:    h.Closed,
			Is24h:     h.Is24h,
			OpenTime:  h.OpenTime,
			CloseTime: h.CloseTime,
		})
	}
	return out
}

// parseSubcategoryIDs converts the request's subcategory_ids strings to
// UUIDs, silently skipping any that don't parse (mirrors how Gallery IDs are
// handled elsewhere in this file).
func parseSubcategoryIDs(ids []string) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for _, idStr := range ids {
		if id, err := uuid.Parse(idStr); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// Create handles entity creation
// @Summary Create a new entity
// @Description Register a new business entity with basic details
// @Tags Entities
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body CreateEntityRequest true "Entity Info"
// @Success 201 {object} dtos.EntityDetailDTO
// @Failure 401 {object} map[string]string
// @Failure 400 {object} map[string]string
// @Router /api/entities [post]
func (h *EntityHandler) Create(c *gin.Context) {
	userID, exists := c.Get("userID")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not authenticated"})
		return
	}

	var req CreateEntityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Parse CategoryID
	categoryID, err := uuid.Parse(req.Category)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid Category ID format"})
		return
	}

	if !validTagline(req.Tagline) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "La frase corta admite hasta 80 caracteres"})
		return
	}
	if req.AttendantName != nil && utf8.RuneCountInString(strings.TrimSpace(*req.AttendantName)) > AttendantNameMax {
		c.JSON(http.StatusBadRequest, gin.H{"error": "El nombre de quien atiende admite hasta 40 caracteres"})
		return
	}

	if !models.ServiceMode(req.ServiceMode).Valid() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid service_mode. Use in_place, delivery or both"})
		return
	}
	if req.BusinessProfile != "" && !ledger.ValidKind(req.BusinessProfile) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid", "message": "Tipo de negocio no válido"})
		return
	}

	entity := models.Entity{
		BusinessProfile: req.BusinessProfile,
		ID:              uuid.New(),
		OwnerID:         userID.(uuid.UUID),
		Name:            req.Name,
		Description:     req.Description,
		Tagline:         taglineOf(req.Tagline),
		AttendantName:   taglineOf(req.AttendantName),
		CategoryID:      categoryID,
		Address:         req.Address,
		City:            req.City,
		ContactInfo:     req.ContactInfo,
		Latitude:        req.Latitude,
		Longitude:       req.Longitude,
		ProfileMediaID:  req.ProfileMediaID,
		BannerMediaID:   req.BannerMediaID,
		ServiceMode:     models.ServiceMode(req.ServiceMode),
	}

	// Handle Gallery: at creation time each photo becomes its own
	// single-photo Post (no shared caption here yet — that comes later via
	// UploadImage/UpdateImageCaption, same as before this changed).
	if len(req.Gallery) > 0 {
		for _, idStr := range req.Gallery {
			mediaID, err := uuid.Parse(idStr)
			if err == nil {
				entity.Posts = append(entity.Posts, models.Post{
					EntityID: entity.ID,
					Photos: []models.EntityPhoto{
						{
							EntityID: entity.ID,
							MediaID:  mediaID,
							Order:    0,
						},
					},
				})
			}
		}
	}

	if err := h.Service.CreateEntity(&entity); err != nil {
		internalError(c, err)
		return
	}

	if len(req.SubcategoryIDs) > 0 {
		if err := h.Service.SetEntitySubcategories(&entity, parseSubcategoryIDs(req.SubcategoryIDs)); err != nil {
			internalError(c, err)
			return
		}
	}

	if len(req.Hours) > 0 {
		if err := h.Service.SetEntityHours(&entity, hoursFromRequest(req.Hours)); err != nil {
			internalError(c, err)
			return
		}
	}

	// Pro de bienvenida de la beta: el primer negocio de cada persona (no bloquea la creación si falla).
	if h.ProPlans != nil {
		if _, err := h.ProPlans.WelcomeGrant(entity.OwnerID, time.Now()); err != nil {
			log.Printf("welcome pro %s: %v", entity.OwnerID, err)
		}
	}

	// Re-fetch to populate all media URLs and associations correctly for the response
	fullEntity, _ := h.Service.FindByID(entity.ID)

	// Map to DTO
	var photos []dtos.PhotoResponse
	for _, p := range fullEntity.Photos {
		photos = append(photos, dtos.PhotoResponse{
			ID:          p.ID,
			URL:         p.Media.URL,
			Order:       p.Order,
			Caption:     p.Post.Caption,
			ContentType: p.Media.ContentType,
			CreatedAt:   p.Post.CreatedAt,
		})
	}

	response := dtos.EntityDetailDTO{
		ID:            fullEntity.ID,
		Subcategories: subcategoryDTOs(fullEntity.Subcategories),
		Name:          fullEntity.Name,
		Description:   fullEntity.Description,
		Tagline:       fullEntity.Tagline,
		AttendantName: fullEntity.AttendantName,
		Category: dtos.CategoryResponse{
			ID:      fullEntity.Category.ID,
			Name:    fullEntity.Category.Name,
			Icon:    fullEntity.Category.Icon,
			Color:   fullEntity.Category.Color,
			Profile: fullEntity.Category.Profile,
		},
		BusinessProfile:    fullEntity.BusinessProfile,
		Address:            fullEntity.Address,
		City:               fullEntity.City,
		ContactInfo:        fullEntity.ContactInfo,
		BannerURL:          fullEntity.BannerURL,
		ProfileURL:         fullEntity.ProfileURL,
		Latitude:           fullEntity.Latitude,
		Longitude:          fullEntity.Longitude,
		VerificationStatus: fullEntity.VerificationStatus,
		IsVerified:         fullEntity.IsVerified,
		OwnerID:            fullEntity.OwnerID,
		CreatedAt:          fullEntity.CreatedAt,
		Photos:             photos,
		ServiceMode:        fullEntity.ServiceMode,
		Hours:              hourDTOs(fullEntity.Hours),
		IsOpenNow:          utils.IsOpenNow(fullEntity.Hours, utils.NowInColombia()),
	}

	c.JSON(http.StatusCreated, response)
}

// FindByID retrieves an entity by its UUID
// @Summary Find entity by ID
// @Description Get full details of a specific business entity
// @Tags Entities
// @Produce json
// @Param id path string true "Entity ID"
// @Success 200 {object} dtos.EntityDetailDTO
// @Failure 400 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Router /api/entities/{id} [get]
func (h *EntityHandler) FindByID(c *gin.Context) {
	idStr := c.Param("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID format"})
		return
	}

	entity, err := h.Service.FindByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Entity not found"})
		return
	}

	// Telemetría de ranking: registrar la vista del perfil (mejor esfuerzo).
	if h.SignalService != nil {
		h.SignalService.Record(entity.ID, models.SignalView)
	}

	var photos []dtos.PhotoResponse
	for _, p := range entity.Photos {
		photos = append(photos, dtos.PhotoResponse{
			ID:          p.ID,
			URL:         p.Media.URL,
			Order:       p.Order,
			Caption:     p.Post.Caption,
			ContentType: p.Media.ContentType,
			CreatedAt:   p.Post.CreatedAt,
		})
	}

	avgRating, reviewCount, _ := h.ReviewService.Summary(id)

	isFavorite := false
	if userIDVal, exists := c.Get("userID"); exists {
		if userID, ok := userIDVal.(uuid.UUID); ok {
			isFavorite, _ = h.FavoriteService.IsFavorite(userID, id)
		}
	}

	response := dtos.EntityDetailDTO{
		ID:            entity.ID,
		Name:          entity.Name,
		Description:   entity.Description,
		Tagline:       entity.Tagline,
		AttendantName: entity.AttendantName,
		Category: dtos.CategoryResponse{
			ID:      entity.Category.ID,
			Name:    entity.Category.Name,
			Icon:    entity.Category.Icon,
			Color:   entity.Category.Color,
			Profile: entity.Category.Profile,
		},
		BusinessProfile:    entity.BusinessProfile,
		Subcategories:      subcategoryDTOs(entity.Subcategories),
		Address:            entity.Address,
		City:               entity.City,
		ContactInfo:        entity.ContactInfo,
		BannerURL:          entity.BannerURL,
		ProfileURL:         entity.ProfileURL,
		Latitude:           entity.Latitude,
		Longitude:          entity.Longitude,
		VerificationStatus: entity.VerificationStatus,
		IsVerified:         entity.IsVerified,
		OwnerID:            entity.OwnerID,
		CreatedAt:          entity.CreatedAt,
		Photos:             photos,
		AvgRating:          avgRating,
		ReviewCount:        reviewCount,
		IsFavorite:         isFavorite,
		ServiceMode:        entity.ServiceMode,
		Hours:              hourDTOs(entity.Hours),
		IsOpenNow:          utils.IsOpenNow(entity.Hours, utils.NowInColombia()),
	}

	c.JSON(http.StatusOK, response)
}

// FindAll retrieves all entities with optional filters
// @Summary Find all entities
// @Description Search entities with geographic and category filters (Map View)
// @Tags Entities
// @Produce json
// @Param lat query number false "Latitude"
// @Param long query number false "Longitude"
// @Param radius query number false "Radius in meters"
// @Param category query string false "Category UUID"
// @Param subcategory query string false "Subcategory UUID"
// @Param q query string false "Free-text search (name, description, address)"
// @Param page query int false "Page number" default(1)
// @Param pageSize query int false "Items per page" default(20)
// @Success 200 {object} EntityPaginatedResponse
// @Failure 500 {object} map[string]string
// @Router /api/entities [get]
func (h *EntityHandler) FindAll(c *gin.Context) {
	latStr := c.Query("lat")
	longStr := c.Query("long")
	radiusStr := c.Query("radius")
	categoryID := c.Query("category")
	subcategoryID := c.Query("subcategory")
	query := strings.TrimSpace(c.Query("q"))
	openNow := c.Query("open_now") == "true"
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "20"))

	var lat, long, radius float64

	if latStr != "" {
		lat, _ = strconv.ParseFloat(latStr, 64)
	}
	if longStr != "" {
		long, _ = strconv.ParseFloat(longStr, 64)
	}
	if radiusStr != "" {
		radius, _ = strconv.ParseFloat(radiusStr, 64)
	}

	entities, total, err := h.Service.FindAll(lat, long, radius, categoryID, subcategoryID, query, openNow, page, pageSize)
	if err != nil {
		internalError(c, err)
		return
	}

	// El resumen de reseñas ya viene en cada fila (misma consulta que la página).
	var dtosList []dtos.EntityMapDTO
	for _, row := range entities {
		e := row.Entity
		dtosList = append(dtosList, dtos.EntityMapDTO{
			ID:            e.ID,
			Name:          e.Name,
			CategoryID:    e.Category.ID,
			CategoryName:  e.Category.Name,
			CategoryIcon:  e.Category.Icon,
			CategoryColor: e.Category.Color,
			ProfileURL:    e.ProfileURL,
			Latitude:      e.Latitude,
			Longitude:     e.Longitude,
			IsVerified:    e.IsVerified,
			AvgRating:     row.AvgRating,
			ReviewCount:   row.ReviewCount,
			ServiceMode:   e.ServiceMode,
			IsOpenNow:     utils.IsOpenNow(e.Hours, utils.NowInCartagena()),
			HasHours:      len(e.Hours) > 0,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"data": dtosList,
		"meta": PaginationMeta{
			Total:    total,
			Page:     page,
			PageSize: pageSize,
		},
	})
}

// FindAllByOwner retrieves all entities for the authenticated owner with pagination
// @Summary Find my entities
// @Description Get a paginated list of business entities owned by the current user
// @Tags Entities
// @Produce json
// @Security BearerAuth
// @Param page query int false "Page number" default(1)
// @Param pageSize query int false "Items per page" default(20)
// @Success 200 {object} map[string]interface{}
// @Failure 500 {object} map[string]string
// @Router /api/entities/mine [get]
func (h *EntityHandler) FindAllByOwner(c *gin.Context) {
	userID, _ := c.Get("userID")

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "20"))

	entities, total, err := h.Service.FindAllByOwner(userID.(uuid.UUID), page, pageSize)
	if err != nil {
		internalError(c, err)
		return
	}

	var response []dtos.EntityOwnerListDTO
	for _, entity := range entities {
		response = append(response, dtos.EntityOwnerListDTO{
			ID:                 entity.ID,
			Name:               entity.Name,
			CategoryName:       entity.Category.Name,
			ProfileURL:         entity.ProfileURL,
			VerificationStatus: entity.VerificationStatus,
			IsVerified:         entity.IsVerified,
			CreatedAt:          entity.CreatedAt,
			Subcategories:      subcategoryDTOs(entity.Subcategories),
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"data": response,
		"meta": gin.H{
			"total":     total,
			"page":      page,
			"page_size": pageSize,
		},
	})
}

// Update modifies an existing entity
// @Summary Update entity
// @Description Update details of a specific business entity (Owner only)
// @Tags Entities
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Entity ID"
// @Param request body CreateEntityRequest true "Update Info"
// @Success 200 {object} models.Entity
// @Failure 400 {object} map[string]string
// @Failure 403 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Router /api/entities/{id} [put]
func (h *EntityHandler) Update(c *gin.Context) {
	idStr := c.Param("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	userID, _ := c.Get("userID")

	// Ownership check
	existing, err := h.Service.FindByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Entity not found"})
		return
	}
	if existing.OwnerID != userID.(uuid.UUID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Unauthorized to update this entity"})
		return
	}

	var req CreateEntityRequest // Reuse same struct for simplicity
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if !validTagline(req.Tagline) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "La frase corta admite hasta 80 caracteres"})
		return
	}
	if req.AttendantName != nil && utf8.RuneCountInString(strings.TrimSpace(*req.AttendantName)) > AttendantNameMax {
		c.JSON(http.StatusBadRequest, gin.H{"error": "El nombre de quien atiende admite hasta 40 caracteres"})
		return
	}

	existing.Name = req.Name
	existing.Description = req.Description
	if req.Tagline != nil {
		existing.Tagline = taglineOf(req.Tagline)
	}
	if req.AttendantName != nil {
		existing.AttendantName = taglineOf(req.AttendantName)
	}
	existing.Address = req.Address
	existing.City = req.City
	existing.ContactInfo = req.ContactInfo
	existing.Latitude = req.Latitude
	existing.Longitude = req.Longitude
	if req.ProfileMediaID != nil {
		existing.ProfileMediaID = req.ProfileMediaID
	}
	if req.BannerMediaID != nil {
		existing.BannerMediaID = req.BannerMediaID
	}

	prevCategory := existing.CategoryID
	if req.Category != "" {
		catID, _ := uuid.Parse(req.Category)
		existing.CategoryID = catID
	}
	if req.BusinessProfile != "" {
		if !ledger.ValidKind(req.BusinessProfile) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid", "message": "Tipo de negocio no válido"})
			return
		}
		existing.BusinessProfile = req.BusinessProfile
	} else {
		// Cambió de categoría y el dueño nunca eligió otro tipo: sigue el que sugiere la nueva categoría.
		h.Service.FollowCategoryProfile(existing, prevCategory)
	}

	if req.ServiceMode != "" {
		if !models.ServiceMode(req.ServiceMode).Valid() {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid service_mode. Use in_place, delivery or both"})
			return
		}
		existing.ServiceMode = models.ServiceMode(req.ServiceMode)
	}

	// Simple gallery replacement strategy:
	// In a real app, you might want more granular sync (add/remove/reorder),
	// but for now, we'll replace the whole list if provided.
	if len(req.Gallery) > 0 {
		var newPosts []models.Post
		for _, idStr := range req.Gallery {
			mediaID, err := uuid.Parse(idStr)
			if err == nil {
				newPosts = append(newPosts, models.Post{
					EntityID: existing.ID,
					Photos: []models.EntityPhoto{
						{
							EntityID: existing.ID,
							MediaID:  mediaID,
							Order:    0,
						},
					},
				})
			}
		}
		existing.Posts = newPosts
	}

	if err := h.Service.UpdateEntity(existing); err != nil {
		internalError(c, err)
		return
	}

	if req.SubcategoryIDs != nil {
		if err := h.Service.SetEntitySubcategories(existing, parseSubcategoryIDs(req.SubcategoryIDs)); err != nil {
			internalError(c, err)
			return
		}
	}

	if req.Hours != nil {
		if err := h.Service.SetEntityHours(existing, hoursFromRequest(req.Hours)); err != nil {
			internalError(c, err)
			return
		}
	}

	// Re-fetch to populate all media URLs and associations correctly for the response
	fullEntity, _ := h.Service.FindByID(existing.ID)

	c.JSON(http.StatusOK, fullEntity)
}

// Delete removes an existing entity
// @Summary Delete entity
// @Description Remove a specific business entity (Owner only)
// @Tags Entities
// @Produce json
// @Security BearerAuth
// @Param id path string true "Entity ID"
// @Success 200 {object} map[string]string
// @Failure 400 {object} map[string]string
// @Failure 403 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Router /api/entities/{id} [delete]
func (h *EntityHandler) Delete(c *gin.Context) {
	idStr := c.Param("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	userID, _ := c.Get("userID")

	// Ownership check
	existing, err := h.Service.FindByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Entity not found"})
		return
	}
	if existing.OwnerID != userID.(uuid.UUID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Unauthorized to delete this entity"})
		return
	}

	if err := h.Service.DeleteEntity(existing); err != nil {
		internalError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Entity deleted successfully"})
}

// UploadImage handles direct image uploads for an entity
// @Summary Upload entity image
// @Description Upload a profile, banner, or gallery image for a specific entity
// @Tags Entities
// @Accept multipart/form-data
// @Produce json
// @Security BearerAuth
// @Param id path string true "Entity ID"
// @Param file formData file true "Image File"
// @Param type formData string true "Image Type (profile, banner, gallery)"
// @Success 200 {object} map[string]string
// @Failure 400 {object} map[string]string
// @Failure 403 {object} map[string]string
// @Failure 500 {object} map[string]string
// @Router /api/entities/{id}/images [post]
func (h *EntityHandler) UploadImage(c *gin.Context) {
	idStr := c.Param("id")
	entityID, err := uuid.Parse(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid Entity ID"})
		return
	}

	userID, _ := c.Get("userID")

	// 1. Ownership Check
	existing, err := h.Service.FindByID(entityID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Entity not found"})
		return
	}
	if existing.OwnerID != userID.(uuid.UUID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Unauthorized to update this entity"})
		return
	}

	// 2. Get file and type
	file, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No file uploaded"})
		return
	}

	imageType := c.PostForm("type") // profile, banner, gallery
	if imageType != "profile" && imageType != "banner" && imageType != "gallery" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid image type. Use: profile, banner, or gallery"})
		return
	}

	// 3. Validate the file (MIME-type sniffing). Gallery posts can be a photo
	// or a short video; profile/banner must always be a still image.
	var contentType string
	if imageType == "gallery" {
		// Los videos pesan mucho más que una foto: sin este tope, un archivo
		// gigante se sube igual y solo falla (o se cuelga) al llegar a S3.
		const maxGalleryVideoBytes = 60 * 1024 * 1024 // 60 MB
		if file.Size > maxGalleryVideoBytes {
			c.JSON(http.StatusBadRequest, gin.H{"error": "El archivo es muy grande (máximo 60 MB)."})
			return
		}
		contentType, err = utils.ValidateGalleryMedia(file)
	} else {
		contentType, err = utils.ValidateImage(file)
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// 4. Process Upload via MediaService
	f, err := file.Open()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not open file"})
		return
	}
	defer f.Close()

	folder := fmt.Sprintf("entities/%s/%s", entityID.String(), imageType)
	media, err := h.MediaService.UploadAndMap(folder, file.Filename, f, contentType, file.Size)
	if err != nil {
		internalErrorMsg(c, err, "No pudimos subir la imagen. Intenta de nuevo.")
		return
	}

	// 5. Update Entity
	switch imageType {
	case "profile":
		existing.ProfileMediaID = &media.ID
		h.Service.UpdateEntity(existing)
	case "banner":
		existing.BannerMediaID = &media.ID
		h.Service.UpdateEntity(existing)
	case "gallery":
		// Cada subida de galería es, por ahora, su propio Post de una sola
		// foto (el front todavía sube de a una) — el modelo ya soporta N
		// fotos por Post para cuando el front suba varias a la vez.
		post := models.Post{
			EntityID: entityID,
			// Caption opcional: el nuevo flujo de "publicar" deja escribirla en
			// la misma pantalla en vez de subir la foto y luego editarla aparte.
			Caption: c.PostForm("caption"),
		}
		h.DB.Create(&post)
		photo := models.EntityPhoto{
			PostID:   post.ID,
			EntityID: entityID,
			MediaID:  media.ID,
		}
		h.DB.Create(&photo)
	}

	c.JSON(http.StatusOK, gin.H{
		"id":           media.ID,
		"url":          media.URL,
		"type":         imageType,
		"content_type": contentType,
	})
}

// DeleteImage removes one gallery photo from an entity (Owner only). Profile
// and banner images are replaced by uploading a new one, not deleted here.
// @Summary Delete a gallery photo
// @Description Removes one photo from an entity's gallery (Owner only)
// @Tags Entities
// @Produce json
// @Security BearerAuth
// @Param id path string true "Entity ID"
// @Param photoId path string true "Photo ID"
// @Success 200 {object} map[string]string
// @Failure 403 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Router /api/entities/{id}/images/{photoId} [delete]
func (h *EntityHandler) DeleteImage(c *gin.Context) {
	entityID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid entity ID"})
		return
	}
	photoID, err := uuid.Parse(c.Param("photoId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid photo ID"})
		return
	}

	userID, _ := c.Get("userID")
	entity, err := h.Service.FindByID(entityID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Entity not found"})
		return
	}
	if entity.OwnerID != userID.(uuid.UUID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Unauthorized to modify this entity"})
		return
	}

	var photo models.EntityPhoto
	if err := h.DB.Where("id = ? AND entity_id = ?", photoID, entityID).First(&photo).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Photo not found"})
		return
	}

	result := h.DB.Delete(&photo)
	if result.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": result.Error.Error()})
		return
	}
	if result.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Photo not found"})
		return
	}

	// Si era la última foto de su Post, no dejamos un Post vacío colgando.
	var remaining int64
	h.DB.Model(&models.EntityPhoto{}).Where("post_id = ?", photo.PostID).Count(&remaining)
	if remaining == 0 {
		h.DB.Delete(&models.Post{}, "id = ?", photo.PostID)
	}

	c.JSON(http.StatusOK, gin.H{"message": "Photo deleted successfully"})
}

type UpdateImageCaptionRequest struct {
	Caption string `json:"caption"`
}

// UpdateImageCaption sets or clears the description shown when a gallery
// photo opens full-screen (Owner only).
// @Summary Update a gallery photo's caption
// @Description Sets the description text shown when the photo opens full-screen (Owner only)
// @Tags Entities
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Entity ID"
// @Param photoId path string true "Photo ID"
// @Param request body UpdateImageCaptionRequest true "New caption"
// @Success 200 {object} map[string]string
// @Failure 403 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Router /api/entities/{id}/images/{photoId} [patch]
func (h *EntityHandler) UpdateImageCaption(c *gin.Context) {
	entityID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid entity ID"})
		return
	}
	photoID, err := uuid.Parse(c.Param("photoId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid photo ID"})
		return
	}

	userID, _ := c.Get("userID")
	entity, err := h.Service.FindByID(entityID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Entity not found"})
		return
	}
	if entity.OwnerID != userID.(uuid.UUID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Unauthorized to modify this entity"})
		return
	}

	var req UpdateImageCaptionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var photo models.EntityPhoto
	if err := h.DB.Where("id = ? AND entity_id = ?", photoID, entityID).First(&photo).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Photo not found"})
		return
	}

	// La descripción es del Post (compartida por todas las fotos del
	// carrusel), no de la foto individual.
	result := h.DB.Model(&models.Post{}).Where("id = ?", photo.PostID).Update("caption", req.Caption)
	if result.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": result.Error.Error()})
		return
	}
	if result.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Photo not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Descripción actualizada", "caption": req.Caption})
}

// FindAllByStatus lists entities filtered by moderation status (Admin only).
// @Summary List entities by verification status
// @Description Get a paginated list of business entities filtered by verification_status (pending, verified, rejected). Defaults to "pending".
// @Tags Admin
// @Produce json
// @Security BearerAuth
// @Param status query string false "Verification status filter" default(pending)
// @Param page query int false "Page number" default(1)
// @Param pageSize query int false "Items per page" default(20)
// @Success 200 {object} map[string]interface{}
// @Failure 403 {object} map[string]string
// @Failure 500 {object} map[string]string
// @Router /api/admin/entities [get]
func (h *EntityHandler) FindAllByStatus(c *gin.Context) {
	status := models.VerificationStatus(c.DefaultQuery("status", string(models.StatusPending)))
	switch status {
	case models.StatusPending, models.StatusVerified, models.StatusRejected:
		// valid
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid status. Use pending, verified or rejected"})
		return
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "20"))

	entities, total, err := h.Service.FindAllByStatus(status, page, pageSize)
	if err != nil {
		internalError(c, err)
		return
	}

	var response []dtos.EntityOwnerListDTO
	for _, entity := range entities {
		response = append(response, dtos.EntityOwnerListDTO{
			ID:                 entity.ID,
			Name:               entity.Name,
			CategoryName:       entity.Category.Name,
			ProfileURL:         entity.ProfileURL,
			VerificationStatus: entity.VerificationStatus,
			IsVerified:         entity.IsVerified,
			CreatedAt:          entity.CreatedAt,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"data": response,
		"meta": PaginationMeta{
			Total:    total,
			Page:     page,
			PageSize: pageSize,
		},
	})
}

type VerifyEntityRequest struct {
	// Nuevo estado: "verified" o "rejected" (también se acepta "pending" para revertir una revisión).
	Status string `json:"status" binding:"required"`
}

// VerifyEntity approves or rejects a business entity (Admin only).
// @Summary Verify or reject an entity
// @Description Sets an entity's verification_status. "verified" also turns on the verified badge (is_verified).
// @Tags Admin
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Entity ID"
// @Param request body VerifyEntityRequest true "New status"
// @Success 200 {object} models.Entity
// @Failure 400 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Router /api/admin/entities/{id}/verify [patch]
func (h *EntityHandler) VerifyEntity(c *gin.Context) {
	idStr := c.Param("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	var req VerifyEntityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	status := models.VerificationStatus(req.Status)
	switch status {
	case models.StatusPending, models.StatusVerified, models.StatusRejected:
		// valid
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid status. Use pending, verified or rejected"})
		return
	}

	entity, err := h.Service.SetVerificationStatus(id, status)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Entity not found"})
		return
	}

	// Solo avisamos en los estados que le importan al dueño (verificado/rechazado);
	// "pending" es el estado inicial y no aporta nada notificarlo.
	if h.PushService != nil {
		switch status {
		case models.StatusVerified:
			h.PushService.Notify(entity.OwnerID, "¡Tu negocio fue verificado!",
				fmt.Sprintf("%s ya tiene el sello de verificado en Empre.", entity.Name),
				map[string]string{"type": "verification", "entity_id": entity.ID.String()})
		case models.StatusRejected:
			h.PushService.Notify(entity.OwnerID, "Verificación rechazada",
				fmt.Sprintf("No pudimos verificar %s. Revisa los datos e inténtalo de nuevo.", entity.Name),
				map[string]string{"type": "verification", "entity_id": entity.ID.String()})
		}
	}

	var photos []dtos.PhotoResponse
	for _, p := range entity.Photos {
		photos = append(photos, dtos.PhotoResponse{
			ID:          p.ID,
			URL:         p.Media.URL,
			Order:       p.Order,
			Caption:     p.Post.Caption,
			ContentType: p.Media.ContentType,
			CreatedAt:   p.Post.CreatedAt,
		})
	}

	response := dtos.EntityDetailDTO{
		ID:            entity.ID,
		Name:          entity.Name,
		Description:   entity.Description,
		Tagline:       entity.Tagline,
		AttendantName: entity.AttendantName,
		Category: dtos.CategoryResponse{
			ID:      entity.Category.ID,
			Name:    entity.Category.Name,
			Icon:    entity.Category.Icon,
			Color:   entity.Category.Color,
			Profile: entity.Category.Profile,
		},
		BusinessProfile:    entity.BusinessProfile,
		Subcategories:      subcategoryDTOs(entity.Subcategories),
		Address:            entity.Address,
		City:               entity.City,
		ContactInfo:        entity.ContactInfo,
		BannerURL:          entity.BannerURL,
		ProfileURL:         entity.ProfileURL,
		Latitude:           entity.Latitude,
		Longitude:          entity.Longitude,
		VerificationStatus: entity.VerificationStatus,
		IsVerified:         entity.IsVerified,
		OwnerID:            entity.OwnerID,
		CreatedAt:          entity.CreatedAt,
		Photos:             photos,
		ServiceMode:        entity.ServiceMode,
		Hours:              hourDTOs(entity.Hours),
		IsOpenNow:          utils.IsOpenNow(entity.Hours, utils.NowInColombia()),
	}

	c.JSON(http.StatusOK, response)
}

// AttendantNameMax es el largo máximo del nombre de quien atiende (3.48).
const AttendantNameMax = 40

// TaglineMax es el largo máximo de la frase corta (cabe en una línea de la tarjeta).
const TaglineMax = 80

func validTagline(t *string) bool {
	return t == nil || utf8.RuneCountInString(strings.TrimSpace(*t)) <= TaglineMax
}

func taglineOf(t *string) string {
	if t == nil {
		return ""
	}
	return strings.TrimSpace(*t)
}
