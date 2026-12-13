// @title Empre Backend API
// @version 1.0
// @description Interactive API documentation for the Local Discovery App.
// @termsOfService http://swagger.io/terms/

// @contact.name API Support
// @contact.url http://www.swagger.io/support
// @contact.email support@swagger.io

// @license.url http://www.apache.org/licenses/LICENSE-2.0.html
// @BasePath /
// @query.collection.format multi

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Type "Bearer <your-token>" to authenticate.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	_ "net/http/pprof" // registra /debug/pprof; solo se expone con ENABLE_PPROF=1 (ver healthHandler.Pprof)
	"os"
	"os/signal"
	"syscall"
	"time"

	"empre_backend/config"
	"empre_backend/internal/database"
	"empre_backend/internal/handlers"
	"empre_backend/internal/middleware"
	"empre_backend/internal/models"
	"empre_backend/internal/observability"
	"empre_backend/internal/repository"
	"empre_backend/internal/services"
	"empre_backend/internal/websocket"

	_ "empre_backend/docs"

	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func main() {
	// Load Config
	cfg := config.LoadConfig()
	// Un secreto débil firma tokens que cualquiera podría falsificar: en producción no se arranca con él.
	secretWarn, secretErr := config.ValidateJWTSecret(cfg.JWTSecret, cfg.IsProduction())
	if secretErr != nil {
		log.Fatal("Configuración insegura: ", secretErr)
	}
	if secretWarn != "" {
		log.Println("Aviso de seguridad: ", secretWarn)
	}

	// Connect to Database
	database.ConnectDB(cfg)

	// Deja lista la tabla entity_photos para la migración al modelo Post
	// (ver el comentario de PrepareForPostMigration): sin esto, AutoMigrate
	// falla la primera vez que corre sobre una base de datos de antes de Post.
	if err := database.PrepareForPostMigration(database.DB); err != nil {
		log.Fatal("No se pudo preparar la base de datos para la migración de Post: ", err)
	}

	// Auto Migrate
	err := database.DB.AutoMigrate(
		&models.User{},
		&models.Entity{},
		&models.Message{},
		&models.Category{},
		&models.Subcategory{},
		&models.Media{},
		&models.Post{},
		&models.EntityPhoto{},
		&models.PasswordResetToken{},
		&models.EmailCode{},
		&models.OwnerNotice{},
		&models.RefreshToken{},
		&models.Review{},
		&models.Favorite{},
		&models.PushToken{},
		&models.BusinessHour{},
		&models.Subscription{},
		&models.SubscriptionPayment{},
		&models.Offer{},
		&models.OfferClaim{},
		&models.BusinessStatus{},
		&models.Signal{},
		&models.Promotion{},
		&models.CategoryRelation{},
		&models.BusinessCategory{},
		&models.Place{},
		&models.Zone{},
		&models.Event{},
		&models.ServiceItem{},
		&models.OfferItem{},
		&models.PromotionItem{},
		&models.AgendaSettings{},
		&models.Appointment{},
		&models.Party{},
		&models.Sale{},
		&models.SaleLine{},
		&models.Expense{},
		&models.CashMove{},
		&models.CashClose{},
		&models.DebtPayment{},
		&models.OpeningDebt{},
		&models.StockItem{},
		&models.StockMovement{},
		&models.InventoryCount{},
		&models.ExpenseLine{},
		&models.ProductSupply{},
		&models.OpenTab{},
		&models.OpenTabLine{},
		&models.Order{},
		&models.OrderLine{},
		&models.VoiceDraft{},
		&models.AIWrite{},
		&models.AIUsage{},
		&models.AskQuestion{},
		&models.UserPlan{},
		&models.OwnerProPlan{},
		&models.ProCoverage{},
		&models.StoreEvent{},
		&models.Section{},
		&models.SubcategorySection{},
		&models.EntitySection{},
		&models.SectionRequest{},
		&models.BusinessAnswer{},
		&models.OfferAlert{},
		&models.WaitlistEntry{},
		&models.EntityGoal{},
	)
	if err != nil {
		log.Fatal("Migration failed: ", err)
	}

	// Restricción anti-solapamiento de la agenda (AutoMigrate no crea exclusiones).
	if err := database.EnsureAgendaConstraints(database.DB); err != nil {
		log.Fatal("No se pudo crear la restricción de la agenda: ", err)
	}

	// Seed default categories (and their subcategories) on a fresh database
	database.SeedCategories(database.DB)
	database.SeedSubcategories(database.DB)
	// Catálogo global de secciones y plantilla de cada subcategoría (se recalcula en cada arranque).
	if err := database.SeedSections(database.DB); err != nil {
		log.Println("Secciones: no se pudo sembrar el catálogo: ", err)
	}

	// Migraciones de datos (idempotentes): extensiones de búsqueda tolerante,
	// jerarquía de categorías, business_categories, places y sinónimos.
	if err := database.EnableSearchExtensions(database.DB); err != nil {
		log.Fatal("No se pudieron habilitar las extensiones de búsqueda: ", err)
	}
	if err := database.MigrateHierarchy(database.DB); err != nil {
		log.Fatal("No se pudo migrar la jerarquía de categorías: ", err)
	}
	// Tipo de negocio (categorías y negocios): se llena donde falte.
	if _, err := database.BackfillProfiles(database.DB); err != nil {
		log.Fatal("No se pudo llenar el tipo de negocio: ", err)
	}
	// Tipo de cada ítem del catálogo (servicio o producto): después del tipo de negocio, que lo usa.
	if err := database.BackfillItemKinds(database.DB); err != nil {
		log.Fatal("No se pudo llenar el tipo de los ítems: ", err)
	}
	if err := database.BackfillOfferItemPhotos(database.DB); err != nil {
		log.Fatal("No se pudieron copiar las fotos de las ofertas: ", err)
	}
	if err := database.FillEmptyHours(database.DB); err != nil {
		log.Fatal("No se pudo completar los horarios: ", err)
	}
	if err := database.MigratePlaces(database.DB); err != nil {
		log.Fatal("No se pudo migrar los places: ", err)
	}
	if err := services.SeedZones(database.DB); err != nil {
		log.Fatal("No se pudieron sembrar las zonas: ", err)
	}
	if err := services.MigrateEntityZones(database.DB); err != nil {
		log.Fatal("No se pudo asignar la zona a los negocios: ", err)
	}
	if err := database.SeedFamilies(database.DB); err != nil {
		log.Fatal("No se pudieron asignar las familias: ", err)
	}
	if err := database.SeedSynonyms(database.DB); err != nil {
		log.Fatal("No se pudieron sembrar los sinónimos: ", err)
	}
	if err := database.EnsureClaimIndexes(database.DB); err != nil {
		log.Fatal("No se pudo crear el índice de reclamos abiertos: ", err)
	}

	// Initialize Router
	// Observabilidad (3.53): cada petición con su id, medida (latencia y código por ruta) y registrada en JSON; un
	// pánico es un 500 con su id. Reemplaza al logger de texto de gin.Default().
	r := gin.New()
	sqlDB, err := database.DB.DB()
	if err != nil {
		log.Fatal("No se pudo leer el pool de la base: ", err)
	}
	observability.Default.SetDB(sqlDB)
	if err := observability.InstrumentGorm(database.DB); err != nil {
		log.Fatal("No se pudo medir la base: ", err)
	}
	// Timing va al final: envuelve la respuesta para poner Server-Timing cuando se pide (prueba de latencia, 3.54).
	r.Use(observability.Middleware(observability.Default), observability.Recovery(observability.Default), observability.Timing())

	// Enable CORS
	r.Use(middleware.CORSMiddleware())

	// Initialize Repositories
	userRepo := repository.NewUserRepository(database.DB)
	categoryRepo := repository.NewCategoryRepository(database.DB)
	entityRepo := repository.NewEntityRepository(database.DB)
	mediaRepo := repository.NewMediaRepository(database.DB)
	chatRepo := repository.NewChatRepository(database.DB)
	passwordResetRepo := repository.NewPasswordResetRepository(database.DB)
	refreshTokenRepo := repository.NewRefreshTokenRepository(database.DB)
	reviewRepo := repository.NewReviewRepository(database.DB)
	favoriteRepo := repository.NewFavoriteRepository(database.DB)
	pushTokenRepo := repository.NewPushTokenRepository(database.DB)
	subscriptionRepo := repository.NewSubscriptionRepository(database.DB)
	offerRepo := repository.NewOfferRepository(database.DB)
	claimRepo := repository.NewClaimRepository(database.DB)
	signalRepo := repository.NewSignalRepository(database.DB)
	promotionRepo := repository.NewPromotionRepository(database.DB)
	searchRepo := repository.NewSearchRepository(database.DB)

	// Initialize Services
	storageService := services.NewStorageService(cfg)
	mediaService := services.NewMediaService(mediaRepo, storageService, cfg.AppURL)

	var mailerService services.MailerService
	if cfg.SMTPHost != "" {
		mailerService = services.NewSMTPMailer(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPass, cfg.SMTPSender)
		log.Println("Email Service: SMTP initialized")
	} else {
		mailerService = services.NewConsoleMailer()
		log.Println("Email Service: Console fallback initialized")
	}

	authService := services.NewAuthService(userRepo, passwordResetRepo, refreshTokenRepo, mailerService, cfg)
	if len(cfg.GoogleClientIDs) > 0 {
		authService.Google = services.NewGoogleVerifier(cfg.GoogleClientIDs)
		log.Printf("Login con Google activo (%d client IDs)", len(cfg.GoogleClientIDs))
	}
	userService := services.NewUserService(userRepo, mediaService)
	entityService := services.NewEntityService(entityRepo, mediaService)
	zoneService := services.NewZoneService(database.DB)
	entityService.Zones = zoneService
	categoryService := services.NewCategoryService(categoryRepo)
	chatService := services.NewChatService(chatRepo)
	reviewService := services.NewReviewService(reviewRepo, claimRepo)
	favoriteService := services.NewFavoriteService(favoriteRepo)
	pushService := services.NewPushService(pushTokenRepo)
	subscriptionService := services.NewSubscriptionService(subscriptionRepo, chatService, pushService, entityService, cfg.WompiPublicKey, cfg.WompiIntegritySecret, cfg.WompiEventsSecret, cfg.WompiRedirectURL)
	if subscriptionService.Enabled() {
		log.Println("Pagos: Wompi habilitado")
	} else {
		log.Println("Pagos: deshabilitados (faltan WOMPI_PUBLIC_KEY / WOMPI_INTEGRITY_SECRET)")
	}
	agendaService := services.NewAgendaService(database.DB, pushService)
	aiService := services.NewAIService(cfg.AIAPIKey, cfg.AIBaseURL, cfg.AIModel)
	// Los tokens de cada llamada a la IA quedan en ai_usage (resumen en GET /api/admin/ai-usage).
	aiUsageService := services.NewAIUsageService(database.DB, services.AIPricesFromEnv())
	aiService.Recorder = aiUsageService.Async()
	if aiService.Enabled() {
		log.Println("AI Assistant: enabled (model " + cfg.AIModel + ")")
	} else {
		log.Println("AI Assistant: disabled (no AI_API_KEY)")
	}

	offerService := services.NewOfferService(offerRepo, entityRepo)
	// Facetas de las ofertas publicadas antes de que existieran. No detiene el arranque.
	if n, err := offerService.BackfillOfferFacets(); err != nil {
		log.Printf("facetas de ofertas: %v", err)
	} else if n > 0 {
		log.Printf("facetas de ofertas: %d puestas al día", n)
	}
	signalService := services.NewSignalService(signalRepo)
	claimService := services.NewClaimService(claimRepo, offerRepo, entityRepo, userRepo, signalService)
	rankingService := services.NewRankingService(entityService, reviewService, offerRepo, signalService)
	promotionService := services.NewPromotionService(promotionRepo, entityRepo)
	offerListService := services.NewOfferListService(offerRepo, promotionRepo)
	searchService := services.NewSearchService(searchRepo, offerRepo)

	// Initialize Handlers
	authHandler := handlers.NewAuthHandler(authService)
	userHandler := handlers.NewUserHandler(userService, mediaService)
	userHandler.Account = services.NewAccountService(database.DB)
	mediaHandler := handlers.NewMediaHandler(mediaService)
	entityHandler := handlers.NewEntityHandler(entityService, mediaService, database.DB, reviewService, favoriteService, pushService, signalService)
	categoryHandler := handlers.NewCategoryHandler(categoryService)
	reviewHandler := handlers.NewReviewHandler(reviewService, userService, entityService, pushService)
	favoriteHandler := handlers.NewFavoriteHandler(favoriteService, entityService, reviewService, pushService, signalService)
	pushHandler := handlers.NewPushHandler(pushService)
	aiHandler := handlers.NewAIHandler(aiService, categoryService)
	paymentHandler := handlers.NewPaymentHandler(subscriptionService, entityService)
	// Empre Pro del dueño comprado en Google Play / App Store (RevenueCat). REVENUECAT_WEBHOOK_SECRET es el valor de la
	// cabecera Authorization que se configura en el webhook de RevenueCat.
	proPlanService := services.NewProPlanService(database.DB, os.Getenv("REVENUECAT_WEBHOOK_SECRET"))
	if proPlanService.Enabled() {
		log.Println("Pagos: compras de las tiendas (RevenueCat) habilitadas")
	}
	proPlanHandler := handlers.NewProPlanHandler(proPlanService)
	// Pro de bienvenida de la beta: WELCOME_PRO_DAYS días para el primer negocio, mientras no pase WELCOME_PRO_UNTIL.
	proPlanService.Welcome = services.ParseWelcomeOffer(os.Getenv("WELCOME_PRO_DAYS"), os.Getenv("WELCOME_PRO_UNTIL"))
	if proPlanService.Welcome.Days > 0 {
		log.Printf("Pro de bienvenida: %d días hasta %s", proPlanService.Welcome.Days, proPlanService.Welcome.Until.Format("2006-01-02"))
	}
	entityHandler.ProPlans = proPlanService
	offerHandler := handlers.NewOfferHandler(offerService)
	// «Avísame» de Ofertas: al publicar, avisa a quien lo pidió en la zona del negocio.
	offerAlertService := services.NewOfferAlertService(database.DB, pushService)
	offerHandler.Alerts = offerAlertService
	offerAlertHandler := handlers.NewOfferAlertHandler(offerAlertService)
	claimHandler := handlers.NewClaimHandler(claimService)
	discoveryHandler := handlers.NewDiscoveryHandler(rankingService)
	statusHandler := handlers.NewStatusHandler(database.DB)
	zoneHandler := handlers.NewZoneHandler(zoneService)
	cellHandler := handlers.NewCellHandler(services.NewCellService(database.DB))
	reviewSnippetHandler := handlers.NewReviewSnippetHandler(services.NewReviewSnippetService(database.DB))
	postFeedHandler := handlers.NewPostFeedHandler(services.NewPostFeedService(database.DB, mediaService))
	eventService := services.NewEventService(database.DB)
	eventHandler := handlers.NewEventHandler(eventService)
	healthHandler := handlers.NewHealthHandler(sqlDB, observability.Default, eventService)
	catalogHandler := handlers.NewCatalogHandler(services.NewCatalogService(database.DB))
	sectionHandler := handlers.NewSectionHandler(services.NewSectionService(database.DB))
	catalogHandler.Sections = sectionHandler.Service
	// Retención: los eventos de uso de más de 180 días se borran al arrancar.
	if n, err := eventService.PurgeOlderThan(time.Now().AddDate(0, 0, -180)); err != nil {
		log.Println("No se pudieron purgar eventos viejos: ", err)
	} else if n > 0 {
		log.Printf("Eventos de uso purgados: %d", n)
	}
	promotionHandler := handlers.NewPromotionHandler(promotionService)
	offerListHandler := handlers.NewOfferListHandler(offerListService)
	offerMarketHandler := handlers.NewOfferMarketHandler(services.NewOfferMarketService(database.DB, reviewService))
	completenessHandler := handlers.NewCompletenessHandler(services.NewCompletenessService(database.DB))
	searchHandler := handlers.NewSearchHandler(searchService)
	askHandler := handlers.NewAskHandler(services.NewAskService(database.DB, searchService, aiService))
	agendaHandler := handlers.NewAgendaHandler(agendaService)
	ledgerService := services.NewLedgerService(database.DB)
	ledgerService.SetVoiceModel(aiService)
	// Los planes (Base y Empre Pro) se cumplen también en el servidor; EMPRE_PLANS=off los apaga para desarrollo.
	ledgerService.PlansEnforced = os.Getenv("EMPRE_PLANS") != "off"
	// Redactar con Empre AI es de Pro y cuenta en el mismo tope del mes (decisión del usuario, 2026-11-17).
	aiHandler.Ledger = ledgerService
	claimService.Sales = ledgerService
	ledgerHandler := handlers.NewLedgerHandler(ledgerService)
	inboxHandler := handlers.NewInboxHandler(services.NewInboxService(database.DB))

	wsHub := websocket.NewHub(database.DB, pushService, subscriptionService)
	go wsHub.Run()
	// Expira los reclamos vencidos y libera sus cupos (vive lo que el proceso).
	go claimService.RunExpirySweeper(time.Minute, nil)
	chatHandler := handlers.NewChatHandler(wsHub, chatService)
	// 2026-11-22 (decisión de Giovanni): sin IA en el chat; la IA queda solo en «Pregúntale a Empre». Sin Classifier
	// ni Ficha, /api/chat/classify, /ai-ficha y /ficha responden 503 y las apps siguen con reglas, lo enseñado y el dueño.
	// Para volver a encenderlas:
	//   chatHandler.Classifier = services.NewIntentClassifier(aiService, database.DB)
	//   chatHandler.Ficha = services.NewFichaAnswerer(aiService, database.DB)
	businessAnswerHandler := handlers.NewBusinessAnswerHandler(services.NewBusinessAnswerService(database.DB))

	// La agenda empuja cambios por WebSocket y corre su proceso de fondo
	// (expiración, recordatorios y cierre) cada 30 segundos.
	agendaService.SetRealtime(wsHub)
	agendaService.StartAgendaJobs(context.Background())
	// Los lunes en la mañana, el aviso de lo que le deben a cada dueño.
	ledgerService.Notify = pushService.Notify
	ledgerService.MediaURL = func(id uuid.UUID) string {
		m, err := mediaService.Repo.FindByID(id)
		if err != nil {
			return ""
		}
		mediaService.PopulateURL(m)
		return m.URL
	}
	ledgerService.StartDebtReminders(context.Background())

	// Routes
	api := r.Group("/api")
	{
		auth := api.Group("/auth")
		{
			// Límite de intentos por IP (fuerza bruta de contraseñas y correos de recuperación en masa). Una app
			// normal no se acerca: entrar es 1 intento, y el refresco va cada ~hora.
			auth.POST("/register", middleware.RateLimit(5, 10*time.Minute), authHandler.Register)
			auth.POST("/login", middleware.RateLimit(10, 5*time.Minute), authHandler.Login)
			auth.POST("/google", middleware.RateLimit(10, 5*time.Minute), authHandler.GoogleLogin)
			auth.POST("/refresh", middleware.RateLimit(30, time.Minute), authHandler.RefreshToken)
			auth.POST("/password-reset/request", middleware.RateLimit(3, 15*time.Minute), authHandler.RequestPasswordReset)
			auth.POST("/password-reset/reset", middleware.RateLimit(10, 15*time.Minute), authHandler.ResetPassword)
		}

		entities := api.Group("/entities")
		{
			// Public viewing (Discovery)
			entities.GET("", entityHandler.FindAll)
			entities.GET("/:id", middleware.OptionalAuth(cfg), entityHandler.FindByID)
			entities.GET("/:id/reviews", reviewHandler.FindByEntity)
			entities.GET("/:id/posts", postFeedHandler.List)
			entities.GET("/:id/offer", offerHandler.Active)
			entities.GET("/:id/offers/active", offerHandler.ActiveList)
			entities.GET("/:id/activity", claimHandler.Activity)
			entities.GET("/:id/status", statusHandler.Get)
			entities.GET("/:id/promotions/active", promotionHandler.Active)
			entities.GET("/:id/catalog", catalogHandler.List)
			// Empre AI en el chat (3.62, F3): lo que enseñó el dueño y cuánto suele tardar en responder (público).
			entities.GET("/:id/answers", businessAnswerHandler.List)
			entities.GET("/:id/reply-time", businessAnswerHandler.ReplyTime)

			// Protected mutations
			entitiesProtected := entities.Use(middleware.AuthMiddleware(cfg))
			{
				entitiesProtected.POST("", entityHandler.Create)
				entitiesProtected.GET("/mine", entityHandler.FindAllByOwner)
				// La meta del mes (tablero «Actividad y meta»): solo el dueño.
				goalHandler := &handlers.GoalHandler{DB: database.DB}
				entitiesProtected.GET("/:id/goal", goalHandler.Get)
				entitiesProtected.PUT("/:id/goal", goalHandler.Put)
				entitiesProtected.DELETE("/:id/goal", goalHandler.Delete)
				entitiesProtected.PUT("/:id", entityHandler.Update)
				// Catálogo de servicios (solo el dueño; la lectura es pública, arriba).
				entitiesProtected.POST("/:id/catalog", catalogHandler.Create)
				entitiesProtected.GET("/:id/sections", sectionHandler.ForEntity)
				entitiesProtected.POST("/:id/sections", sectionHandler.Add)
				entitiesProtected.POST("/:id/sections/requests", sectionHandler.Request)
				entitiesProtected.POST("/:id/catalog/confirm", catalogHandler.Confirm)
				entitiesProtected.PUT("/:id/catalog/:itemId", catalogHandler.Update)
				entitiesProtected.PUT("/:id/catalog/:itemId/kind", catalogHandler.SetKind)
				entitiesProtected.PUT("/:id/catalog/:itemId/photos", catalogHandler.SetPhotos)
				entitiesProtected.POST("/:id/catalog/kinds/confirm", catalogHandler.ConfirmKinds)
				entitiesProtected.DELETE("/:id/catalog/:itemId", catalogHandler.Retire)
				entitiesProtected.DELETE("/:id", entityHandler.Delete)
				entitiesProtected.POST("/:id/images", entityHandler.UploadImage)
				entitiesProtected.DELETE("/:id/images/:photoId", entityHandler.DeleteImage)
				entitiesProtected.PATCH("/:id/images/:photoId", entityHandler.UpdateImageCaption)
				entitiesProtected.POST("/:id/favorite", favoriteHandler.Add)
				entitiesProtected.DELETE("/:id/favorite", favoriteHandler.Remove)
				entitiesProtected.GET("/:id/followers", favoriteHandler.FollowerCount)
				entitiesProtected.POST("/:id/reviews", reviewHandler.Upsert)
				entitiesProtected.DELETE("/:id/reviews", reviewHandler.Delete)
				entitiesProtected.GET("/:id/reviews/mine", reviewHandler.FindMine)
				entitiesProtected.GET("/:id/subscription", paymentHandler.GetSubscription)
				entitiesProtected.POST("/:id/subscription/checkout", paymentHandler.CreateCheckout)
				entitiesProtected.POST("/:id/offers", offerHandler.Publish)
				entitiesProtected.GET("/:id/offers", offerHandler.List)
				entitiesProtected.GET("/:id/offers/stats", offerHandler.Stats)
				entitiesProtected.GET("/:id/completeness", completenessHandler.Get)
				entitiesProtected.PUT("/:id/answers", businessAnswerHandler.Upsert)
				entitiesProtected.DELETE("/:id/answers/:answerId", businessAnswerHandler.Delete)
				entitiesProtected.GET("/:id/answers/unanswered", businessAnswerHandler.Unanswered)
				entitiesProtected.PATCH("/:id/answers/chat", businessAnswerHandler.SetChat)
				entitiesProtected.PATCH("/:id/status", statusHandler.Update)
				entitiesProtected.POST("/:id/promotions", promotionHandler.Publish)
				entitiesProtected.GET("/:id/promotions", promotionHandler.List)

				// Agenda de citas
				entitiesProtected.GET("/:id/agenda/summary", agendaHandler.Summary)
				entitiesProtected.GET("/:id/agenda/availability", agendaHandler.Availability)
				entitiesProtected.GET("/:id/agenda", agendaHandler.BusinessView)
				entitiesProtected.GET("/:id/agenda/settings", agendaHandler.GetSettings)
				entitiesProtected.PUT("/:id/agenda/settings", agendaHandler.UpdateSettings)
				entitiesProtected.GET("/:id/agenda/services", agendaHandler.ListServices)
				entitiesProtected.POST("/:id/agenda/services", agendaHandler.CreateService)
				entitiesProtected.PUT("/:id/agenda/services/:serviceId", agendaHandler.UpdateService)
				entitiesProtected.DELETE("/:id/agenda/services/:serviceId", agendaHandler.DeleteService)
				entitiesProtected.POST("/:id/agenda/appointments", agendaHandler.CreateOwnerAppointment)
				entitiesProtected.POST("/:id/agenda/blocks", agendaHandler.CreateBlock)
				entitiesProtected.DELETE("/:id/agenda/blocks/:blockId", agendaHandler.DeleteBlock)
				// Lista de espera del día: anotarse (cliente) y verla (dueño).
				entitiesProtected.POST("/:id/waitlist", middleware.RateLimit(10, time.Minute), agendaHandler.JoinWaitlist)
				entitiesProtected.GET("/:id/waitlist", agendaHandler.BusinessWaitlist)

				// Administración del negocio (solo el dueño)
				entitiesProtected.POST("/:id/ledger/sales", ledgerHandler.CreateSale)
				entitiesProtected.GET("/:id/ledger/sales", ledgerHandler.ListSales)
				entitiesProtected.POST("/:id/ledger/sales/:saleId/void", ledgerHandler.VoidSale)
				entitiesProtected.PUT("/:id/ledger/sales/:saleId/method", ledgerHandler.SetSaleMethod)
				entitiesProtected.POST("/:id/ledger/claims/:claimId/sale", ledgerHandler.RecordClaimSale)
				entitiesProtected.POST("/:id/ledger/expenses", ledgerHandler.CreateExpense)
				entitiesProtected.GET("/:id/ledger/expenses", ledgerHandler.ListExpenses)
				entitiesProtected.GET("/:id/ledger/expenses/usual", ledgerHandler.UsualExpenses)
				entitiesProtected.POST("/:id/ledger/expenses/:expenseId/void", ledgerHandler.VoidExpense)
				entitiesProtected.GET("/:id/ledger/cash", ledgerHandler.CashDay)
				entitiesProtected.POST("/:id/ledger/cash/moves", ledgerHandler.CreateCashMove)
				entitiesProtected.POST("/:id/ledger/cash/moves/:moveId/void", ledgerHandler.VoidCashMove)
				entitiesProtected.POST("/:id/ledger/cash/close", ledgerHandler.CloseCash)
				entitiesProtected.POST("/:id/ledger/parties", ledgerHandler.CreateParty)
				entitiesProtected.GET("/:id/ledger/parties", ledgerHandler.ListParties)
				entitiesProtected.PATCH("/:id/ledger/parties/:partyId", ledgerHandler.UpdateParty)
				entitiesProtected.GET("/:id/ledger/parties/:partyId/payments", ledgerHandler.ListPayments)
				entitiesProtected.POST("/:id/ledger/payments", ledgerHandler.CreatePayment)
				entitiesProtected.POST("/:id/ledger/opening-debts", ledgerHandler.AddOpeningDebt)
				entitiesProtected.GET("/:id/ledger/items", ledgerHandler.ListItems)
				entitiesProtected.PUT("/:id/ledger/items/:itemId/cost", ledgerHandler.SetItemCost)
				entitiesProtected.GET("/:id/ledger/summary", ledgerHandler.Summary)
				entitiesProtected.GET("/:id/ledger/analytics", ledgerHandler.Analytics)
				entitiesProtected.GET("/:id/ledger/export", ledgerHandler.Export)
				entitiesProtected.GET("/:id/ledger/inventory", ledgerHandler.Inventory)
				entitiesProtected.GET("/:id/ledger/inventory/page", ledgerHandler.InventoryPage)
				entitiesProtected.GET("/:id/ledger/inventory/counts", ledgerHandler.InventoryCounts)
				entitiesProtected.GET("/:id/ledger/inventory/summary", ledgerHandler.InventorySummary)
				entitiesProtected.GET("/:id/ledger/inventory/items", ledgerHandler.InventoryItems)
				entitiesProtected.GET("/:id/ledger/inventory/names", ledgerHandler.InventoryNames)
				entitiesProtected.POST("/:id/ledger/inventory/setup", ledgerHandler.InventorySetup)
				entitiesProtected.PUT("/:id/ledger/inventory/:ref/settings", ledgerHandler.InventorySettings)
				entitiesProtected.PUT("/:id/ledger/inventory/:ref/level", ledgerHandler.InventoryLevel)
				entitiesProtected.POST("/:id/ledger/inventory/:ref/arrived", ledgerHandler.InventoryArrived)
				entitiesProtected.PUT("/:id/ledger/inventory/:ref/ingredients", ledgerHandler.InventoryIngredients)
				entitiesProtected.GET("/:id/ledger/tabs", ledgerHandler.ListTabs)
				entitiesProtected.POST("/:id/ledger/tabs", ledgerHandler.OpenTab)
				entitiesProtected.POST("/:id/ledger/tabs/:tabId/lines", ledgerHandler.AddToTab)
				entitiesProtected.DELETE("/:id/ledger/tabs/:tabId/lines/:lineId", ledgerHandler.RemoveFromTab)
				entitiesProtected.POST("/:id/ledger/tabs/:tabId/pay", ledgerHandler.PayTab)
				entitiesProtected.POST("/:id/ledger/tabs/:tabId/cancel", ledgerHandler.CancelTab)
				// Pedidos bajo encargo (2026-11-29).
				entitiesProtected.GET("/:id/ledger/orders", ledgerHandler.ListOrders)
				entitiesProtected.POST("/:id/ledger/orders", ledgerHandler.CreateOrder)
				entitiesProtected.GET("/:id/ledger/orders/:orderId", ledgerHandler.GetOrder)
				entitiesProtected.PATCH("/:id/ledger/orders/:orderId", ledgerHandler.UpdateOrder)
				entitiesProtected.POST("/:id/ledger/orders/:orderId/lines", ledgerHandler.AddOrderLines)
				entitiesProtected.PATCH("/:id/ledger/orders/:orderId/lines/:lineId", ledgerHandler.UpdateOrderLine)
				entitiesProtected.DELETE("/:id/ledger/orders/:orderId/lines/:lineId", ledgerHandler.RemoveOrderLine)
				entitiesProtected.POST("/:id/ledger/inventory/adjust", ledgerHandler.InventoryAdjust)
				entitiesProtected.POST("/:id/ledger/inventory/count", ledgerHandler.InventoryCount)
				entitiesProtected.POST("/:id/ledger/supplies", ledgerHandler.CreateSupply)
				entitiesProtected.DELETE("/:id/ledger/supplies/:ref", ledgerHandler.ArchiveSupply)
				entitiesProtected.GET("/:id/ledger/insights", ledgerHandler.Insights)
				entitiesProtected.POST("/:id/ledger/voice/parse", ledgerHandler.VoiceParse)
				entitiesProtected.GET("/:id/ledger/voice/usage", ledgerHandler.VoiceUsage)
				entitiesProtected.POST("/:id/ledger/voice/:draftId/confirm", ledgerHandler.VoiceConfirm)
				entitiesProtected.POST("/:id/ledger/voice/:draftId/discard", ledgerHandler.VoiceDiscard)
			}
		}

		categories := api.Group("/categories")
		{
			// Public viewing. Mutations live under /admin (admin only).
			categories.GET("", categoryHandler.FindAll)
			categories.GET("/:id", categoryHandler.FindByID)
		}

		// Descubrimiento: ranking contextual + diversificación (público).
		api.GET("/discovery", discoveryHandler.Discover)
		api.GET("/discovery/sections", discoveryHandler.Sections)
		// Negocios agrupados en casillas para el mapa lejano (público).
		api.GET("/discovery/cells", cellHandler.List)
		// La frase de reseña de los destacados (público).
		api.GET("/discovery/review-snippets", reviewSnippetHandler.List)

		// Zonas con nombre de una ciudad (público).
		api.GET("/zones", zoneHandler.List)

		// Medición de uso anónima (público, con límite de peticiones).
		api.POST("/events", middleware.RateLimit(30, time.Minute), eventHandler.Ingest)

		// Pestaña Ofertas: relámpagos y promociones activos (público).
		api.GET("/offers", offerListHandler.List)
		// Vitrina de ofertas (3.38): pública; con sesión suma «Recomendado para ti».
		api.GET("/offers/market", middleware.OptionalAuth(cfg), middleware.RateLimit(60, time.Minute), offerMarketHandler.Market)
		api.GET("/offers/market/all", middleware.RateLimit(120, time.Minute), offerMarketHandler.MarketAll)

		// Búsqueda por niveles + chips dinámicos (público).
		api.GET("/search", searchHandler.Search)
		// Pregúntale a Empre llama a la IA (lo que ya entendió se guarda unas horas): tope por IP para que nadie gaste
		// los créditos en bucle. Con sesión, el tope va por usuario.
		// Con IA pide cuenta y gasta el cupo del mes (10 gratis, 300 con la suscripción); ai=0 (Vitrina) es público.
		api.GET("/ask", middleware.OptionalAuth(cfg), middleware.RateLimit(20, time.Minute), middleware.RateLimit(300, 24*time.Hour), askHandler.Ask)
		api.GET("/ask/quota", middleware.AuthMiddleware(cfg), askHandler.Quota)
		api.GET("/categories/chips", searchHandler.Chips)

		// Ofertas: acciones del negocio (quick actions, republish) y reclamo
		// del usuario. La publicación/listado vive bajo /entities/:id/offers.
		offers := api.Group("/offers")
		offers.Use(middleware.AuthMiddleware(cfg))
		{
			// «Este mes ahorraste» (3.48): solo con sesión.
			offers.GET("/savings", offerMarketHandler.MonthSavings)
			// «Completa tu plan» (3.49): después de reclamar.
			offers.GET("/:id/next", offerMarketHandler.Next)
			offers.PATCH("/:id", offerHandler.QuickAction)
			offers.POST("/:id/republish", offerHandler.Republish)
			offers.POST("/:id/claim", middleware.RateLimit(5, time.Minute), claimHandler.Claim)
		}

		// «Avísame» de Ofertas: avisos por zona y categoría.
		offerAlerts := api.Group("/offer-alerts")
		offerAlerts.Use(middleware.AuthMiddleware(cfg))
		{
			offerAlerts.GET("", offerAlertHandler.Mine)
			offerAlerts.POST("", middleware.RateLimit(20, time.Minute), offerAlertHandler.Create)
			offerAlerts.DELETE("/:id", offerAlertHandler.Remove)
		}

		// Promociones: edición/estado (la publicación/listado vive bajo
		// /entities/:id/promotions).
		promotions := api.Group("/promotions")
		promotions.Use(middleware.AuthMiddleware(cfg))
		{
			promotions.PATCH("/:id", promotionHandler.Update)
		}

		// Reclamos y canje (autenticados). El canje lleva un límite más alto
		// porque el negocio escanea varios códigos seguidos.
		claims := api.Group("/claims")
		claims.Use(middleware.AuthMiddleware(cfg))
		{
			claims.GET("/mine", claimHandler.Mine)
			claims.GET("/:id", claimHandler.Get)
			claims.DELETE("/:id", claimHandler.Cancel)
			claims.POST("/:id/redeem", middleware.RateLimit(20, time.Minute), claimHandler.Redeem)
			claims.POST("/:id/confirm", claimHandler.Confirm)
			claims.POST("/redeem-code", middleware.RateLimit(20, time.Minute), claimHandler.RedeemCode)
		}

		// WebSocket & Chat History
		chatGroup := api.Group("/chat")
		chatGroup.Use(middleware.AuthMiddleware(cfg))
		{
			chatGroup.GET("/ws", chatHandler.HandleWebSocket)
			chatGroup.GET("/conversations", chatHandler.FindAllConversations)
			chatGroup.GET("/history/:entity_id", chatHandler.FindMessagesHistory)
			chatGroup.POST("/ai-answer/:entity_id", chatHandler.AIAnswer)
			chatGroup.POST("/ai-unknown/:entity_id", chatHandler.AIUnknown)
			chatGroup.POST("/classify/:entity_id", chatHandler.Classify)
			// Empre AI lee la ficha publicada (nivel 3): en un chat y en «Pregúntales a los N».
			chatGroup.POST("/ai-ficha/:entity_id", middleware.RateLimit(12, time.Minute), chatHandler.AIFicha)
			chatGroup.POST("/ficha", middleware.RateLimit(12, time.Minute), chatHandler.FichaMany)
		}

		// Citas (cliente y negocio; la autorización se resuelve por cita)
		appointments := api.Group("/appointments")
		appointments.Use(middleware.AuthMiddleware(cfg))
		{
			appointments.POST("", agendaHandler.Create)
			appointments.GET("/mine", agendaHandler.Mine)
			appointments.GET("/:id", agendaHandler.Get)
			appointments.POST("/:id/accept", agendaHandler.Accept)
			appointments.POST("/:id/decline", agendaHandler.Decline)
			appointments.POST("/:id/cancel", agendaHandler.Cancel)
			appointments.POST("/:id/outcome", agendaHandler.Outcome)
		}

		// Lista de espera: las mías, tomar la hora que se liberó o salirme.
		waitlist := api.Group("/waitlist")
		waitlist.Use(middleware.AuthMiddleware(cfg))
		{
			waitlist.GET("/mine", agendaHandler.MyWaitlist)
			waitlist.POST("/:id/take", agendaHandler.TakeWaitlistOffer)
			waitlist.DELETE("/:id", agendaHandler.LeaveWaitlist)
		}

		// Images (Public Proxy for <img> tags)
		api.GET("/images/:id", mediaHandler.FindMedia)
		imagesProtected := api.Group("/images")
		imagesProtected.Use(middleware.AuthMiddleware(cfg))
		{
			// Subida suelta (devuelve el id del medio): con tope de peso y límite de peticiones por usuario.
			imagesProtected.POST("/upload", middleware.RateLimit(20, time.Minute), mediaHandler.Upload)
		}

		// Users (Protected)
		usersProtected := api.Group("/users")
		usersProtected.Use(middleware.AuthMiddleware(cfg))
		{
			usersProtected.GET("/me", userHandler.FindMe)
			usersProtected.POST("/me/accept-terms", userHandler.AcceptTerms)
			usersProtected.GET("/me/pro", proPlanHandler.Overview)
			usersProtected.PUT("/me/pro/coverage", proPlanHandler.SetCoverage)
			// Eliminar la cuenta (lo exigen las tiendas). Con tope para que no sirva para adivinar la contraseña.
			usersProtected.DELETE("/me", middleware.RateLimit(5, time.Hour), userHandler.DeleteMe)
			usersProtected.POST("/me/verify-email/send", middleware.RateLimit(5, time.Hour), authHandler.SendEmailCode)
			usersProtected.POST("/me/verify-email", middleware.RateLimit(10, 15*time.Minute), authHandler.VerifyEmail)
			usersProtected.POST("/profile/image", userHandler.UploadProfileImage)
			usersProtected.GET("/me/favorites", favoriteHandler.FindMine)
			usersProtected.GET("/me/novedades", favoriteHandler.Novedades)
			usersProtected.GET("/me/inbox-summary", inboxHandler.Summary)
			usersProtected.POST("/me/novedades/seen", favoriteHandler.MarkNovedadesSeen)
			usersProtected.POST("/push-token", pushHandler.Register)
			usersProtected.DELETE("/push-token", pushHandler.Remove)
		}

		// Asistente de IA para crear negocios (solo dueños autenticados).
		aiGroup := api.Group("/ai")
		aiGroup.Use(middleware.AuthMiddleware(cfg))
		{
			// El asistente manda toda la conversación en cada turno: tope por usuario (además del tamaño, en el handler).
			// Asistente para crear negocio: 20 mensajes al día por usuario (un negocio se crea en ~8-15; si se acaban,
			// el formulario sigue con lo que lleva el borrador).
			aiGroup.POST("/business-assistant", middleware.RateLimit(10, time.Minute), middleware.RateLimit(20, 24*time.Hour), aiHandler.BusinessAssistant)
			aiGroup.POST("/writing-assistant", aiHandler.ImproveText)
		}

		// Admin (Protected, role=admin only)
		adminGroup := api.Group("/admin")
		adminGroup.Use(middleware.AuthMiddleware(cfg), middleware.RequireAdmin())
		{
			adminGroup.GET("/entities", entityHandler.FindAllByStatus)
			adminGroup.GET("/events/summary", eventHandler.Summary)
			adminGroup.GET("/health", healthHandler.AdminHealth)
			adminGroup.GET("/ai-usage", (&handlers.AIUsageHandler{Usage: aiUsageService}).Summary)
			adminGroup.POST("/users/:id/plan", askHandler.GrantPlan)
			adminGroup.POST("/entities/:id/pro", ledgerHandler.SetPro)
			adminGroup.PATCH("/entities/:id/verify", entityHandler.VerifyEntity)

			adminGroup.POST("/categories", categoryHandler.Create)
			adminGroup.PUT("/categories/:id", categoryHandler.Update)
			adminGroup.DELETE("/categories/:id", categoryHandler.Delete)

			adminGroup.POST("/subcategories", categoryHandler.CreateSubcategory)
			adminGroup.PUT("/subcategories/:id", categoryHandler.UpdateSubcategory)
			adminGroup.DELETE("/subcategories/:id", categoryHandler.DeleteSubcategory)

			adminGroup.GET("/section-requests", sectionHandler.ListRequests)
			adminGroup.POST("/section-requests/:requestId", sectionHandler.ResolveRequest)
		}

		// Catálogo global de secciones (para «Más secciones»). Requiere sesión.
		sectionsGroup := api.Group("/sections")
		sectionsGroup.Use(middleware.AuthMiddleware(cfg))
		{
			sectionsGroup.GET("", sectionHandler.Catalog)
		}

		// Pagos (webhook público: lo llama Wompi, no un usuario autenticado;
		// se protege con la firma de eventos en vez de un JWT).
		paymentsGroup := api.Group("/payments")
		{
			paymentsGroup.POST("/wompi/webhook", paymentHandler.Webhook)
			paymentsGroup.POST("/revenuecat/webhook", middleware.RateLimit(120, time.Minute), proPlanHandler.RevenueCatWebhook)
		}

		// Swagger Documentation
		// Swagger muestra el mapa completo de la API: en producción solo con ENABLE_SWAGGER=1.
		if !cfg.IsProduction() || os.Getenv("ENABLE_SWAGGER") == "1" {
			api.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler, ginSwagger.DefaultModelsExpandDepth(2), ginSwagger.PersistAuthorization(true)))
		}
	}

	// Salud y métricas (3.53): /health (vive), /ready (la base responde), /metrics (Prometheus, protegido).
	// Páginas legales públicas: las URL que piden Google Play y la App Store.
	r.GET("/", handlers.LegalPage("inicio.html"))
	r.GET("/privacidad", handlers.LegalPage("privacidad.html"))
	r.GET("/terminos", handlers.LegalPage("terminos.html"))
	// Restablecer la contraseña desde el enlace del correo (la página llama a /api/auth/password-reset/reset).
	r.GET("/restablecer", handlers.LegalPage("restablecer.html"))
	// El ticket digital de una venta: el negocio lo manda por WhatsApp a su cliente (/t/<id de la venta>).
	r.GET("/t/:saleId", ledgerHandler.ReceiptPage)
	r.GET("/eliminar-cuenta", handlers.LegalPage("eliminar-cuenta.html"))
	r.GET("/health", healthHandler.Health)
	r.GET("/ready", healthHandler.Ready)
	r.GET("/metrics", healthHandler.Metrics)
	if os.Getenv("ENABLE_PPROF") == "1" {
		r.GET("/debug/pprof/*any", healthHandler.Pprof)
	}

	// Servidor con límites (3.53): un cliente lento no retiene conexiones para siempre (ReadHeaderTimeout) y las
	// inactivas se cierran. Sin ReadTimeout/WriteTimeout globales: cortarían el chat (WebSocket) y las subidas.
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	// Pool precalentado (3.54): las conexiones se abren ahora y no en la primera pantalla de alguien.
	warmCtx, warmCancel := context.WithTimeout(context.Background(), 10*time.Second)
	warmStart := time.Now()
	_, idle := config.NormalizePool(cfg.DBMaxOpenConns, cfg.DBMaxIdleConns)
	warmed := database.WarmPool(warmCtx, sqlDB, config.WarmCount(cfg.DBWarmConns, idle))
	warmCancel()
	log.Printf("Pool de la base: %d conexiones listas en %d ms", warmed, time.Since(warmStart).Milliseconds())

	go func() {
		log.Printf("Server starting on port %s", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal("Server start failed: ", err)
		}
	}()

	// Apagado ordenado: al recibir Ctrl+C o SIGTERM (un despliegue), deja terminar lo que está en curso hasta 15 s.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	log.Println("Apagando: terminando las peticiones en curso…")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Println("El apagado no terminó a tiempo: ", err)
	}
	if sqlDB, err := database.DB.DB(); err == nil {
		_ = sqlDB.Close()
	}
}
