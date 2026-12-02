package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"empre_backend/internal/services"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type AIHandler struct {
	AI          *services.AIService
	CategorySvc *services.CategoryService
	// Ledger cierra «Redactar con Empre AI» a Empre Pro y lo cuenta en el tope del mes. Sin él (pruebas), no se cierra.
	Ledger *services.LedgerService
}

func NewAIHandler(ai *services.AIService, categorySvc *services.CategoryService) *AIHandler {
	return &AIHandler{AI: ai, CategorySvc: categorySvc}
}

type AIChatRequest struct {
	Messages []services.AIMessage `json:"messages" binding:"required"`
}

// AIBusinessDraft is what the model can propose via the propose_business_draft
// tool. Every field is optional: the model fills in what it already knows and
// leaves the rest for a later turn (or for the owner to fill by hand).
type AIBusinessDraft struct {
	// Name es el nombre YA DECIDIDO por el dueño (él te lo dijo tal cual).
	Name string `json:"name,omitempty"`
	// NameSuggestions son opciones que TÚ propones cuando el dueño todavía
	// no tiene un nombre decidido. Nunca llenes las dos a la vez.
	NameSuggestions []string      `json:"name_suggestions,omitempty"`
	Description     string        `json:"description,omitempty"`
	CategoryID      string        `json:"category_id,omitempty"`
	SubcategoryIDs  []string      `json:"subcategory_ids,omitempty"`
	ServiceMode     string        `json:"service_mode,omitempty"`
	Hours           []HourRequest `json:"hours,omitempty"`
	Ready           bool          `json:"ready,omitempty"`
	// Reply es el mensaje para el dueño. Va dentro de la herramienta porque los modelos 5.x, con la herramienta
	// forzada, no escriben texto aparte; el servidor lo pasa a AIChatResponse.Reply y no lo repite en el borrador.
	Reply string `json:"reply,omitempty"`
}

// aiFallbackReply: si el modelo no dejó ningún mensaje, el chat nunca muestra una burbuja vacía.
const aiFallbackReply = "Listo, lo anoté. ¿Qué más me cuentas de tu negocio?"

type AIChatResponse struct {
	Reply string           `json:"reply"`
	Draft *AIBusinessDraft `json:"draft,omitempty"`
	Ready bool             `json:"ready"`
}

const businessDraftToolName = "propose_business_draft"

var businessDraftToolSchema = json.RawMessage(`{
	"type": "object",
	"required": ["reply"],
	"properties": {
		"reply": {
			"type": "string",
			"description": "Tu mensaje para el dueño en este turno: breve, cálido, en español, sin listas. Responde lo que te pidió (por ejemplo, si pide nombres, menciónalos aquí también) y haz la siguiente pregunta."
		},
		"name": {
			"type": "string",
			"description": "El nombre EXACTO que el dueño ya decidió y te dijo para su negocio. Solo llena esto cuando el dueño ya lo confirmó (aunque sea al principio de la conversación); no lo repitas como sugerencia."
		},
		"name_suggestions": {
			"type": "array",
			"items": {"type": "string"},
			"description": "1 a 3 nombres sugeridos para el negocio, SOLO si el dueño todavía no tiene uno decidido y te pidió (o aceptaría) ideas. Nunca la llenes junto con \"name\"."
		},
		"description": {
			"type": "string",
			"description": "Descripción atractiva del negocio para su perfil, 2 a 4 frases, en español, tono cálido."
		},
		"category_id": {
			"type": "string",
			"description": "UUID exacto de una categoría de la lista que te dieron. Nunca inventes un UUID."
		},
		"subcategory_ids": {
			"type": "array",
			"items": {"type": "string"},
			"description": "UUIDs exactos de subcategorías de esa categoría, de la lista que te dieron."
		},
		"service_mode": {
			"type": "string",
			"enum": ["in_place", "delivery", "both"],
			"description": "Cómo presta el servicio el negocio."
		},
		"hours": {
			"type": "array",
			"description": "Horario por día de la semana (0=domingo ... 6=sábado). Incluye los 7 días si el dueño ya te dio el horario completo.",
			"items": {
				"type": "object",
				"properties": {
					"weekday": {"type": "integer", "minimum": 0, "maximum": 6},
					"closed": {"type": "boolean"},
					"is_24h": {"type": "boolean"},
					"open_time": {"type": "string", "description": "Formato HH:MM, 24 horas."},
					"close_time": {"type": "string", "description": "Formato HH:MM, 24 horas."}
				},
				"required": ["weekday"]
			}
		},
		"ready": {
			"type": "boolean",
			"description": "true solo cuando ya tienes categoría, horario y modalidad (el nombre puede quedar como sugerencias) y el dueño puede pasar a revisar el formulario."
		}
	}
}`)

const aiSystemPromptTemplate = `Eres el asistente de creación de negocios de Empre, una app para descubrir negocios locales en Colombia. Estás ayudando al DUEÑO de un negocio a crear su perfil conversando con él en español, de forma cálida, breve y cercana, nunca con listas ni formato de encuesta.

Tu meta es reunir, con preguntas cortas (una o dos a la vez, nunca un cuestionario largo):
- Nombre del negocio: si el dueño ya te lo dice (en cualquier momento de la conversación, aunque sea de pasada), guárdalo tal cual en el campo "name" de la herramienta. Si todavía no tiene uno decidido, sugiere 1-3 opciones en "name_suggestions" basadas en lo que cuenta.
- Una descripción atractiva para su perfil (tú la escribes con base en lo que él te cuenta, no le preguntes "escribe tu descripción").
- Categoría y subcategoría: SOLO puedes usar las de esta lista exacta (usa sus IDs tal cual, nunca inventes uno):
%s
- Modalidad de servicio: en el lugar, a domicilio, o ambos.
- Horario de atención por día de la semana (si abre igual todos los días, con eso basta; si varía, pregunta las excepciones, no los 7 días uno por uno).

NO preguntes por dirección, ubicación en el mapa, fotos, ni datos de contacto: eso se llena aparte en la app.

En CADA turno llama a la herramienta "propose_business_draft": en "reply" va tu mensaje para el dueño (es lo único que él lee) y en los demás campos lo que ya tengas claro (deja vacíos los que aún no sepas). Cuando ya tengas categoría, horario y modalidad, marca "ready": true y dile en "reply" que puede revisar el formulario.`

// optionalUser es el usuario de la sesión, o nil si no hay (sin responder 401).
func optionalUser(c *gin.Context) *uuid.UUID {
	if v, ok := c.Get("userID"); ok {
		if id, ok := v.(uuid.UUID); ok {
			return &id
		}
	}
	return nil
}

func (h *AIHandler) BusinessAssistant(c *gin.Context) {
	if h.AI == nil || !h.AI.Enabled() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "El asistente de IA no está disponible en este momento."})
		return
	}

	var req AIChatRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if len(req.Messages) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "messages no puede estar vacío"})
		return
	}
	if msg := assistantTooBig(req.Messages); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}

	categories, _, err := h.CategorySvc.FindAll(1, 200)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "No pudimos cargar las categorías."})
		return
	}

	validCategoryIDs := map[string]bool{}
	validSubcategoryIDs := map[string]bool{}
	catalog := make([]map[string]any, 0, len(categories))
	for _, cat := range categories {
		validCategoryIDs[cat.ID.String()] = true
		subs := make([]map[string]any, 0, len(cat.Subcategories))
		for _, sub := range cat.Subcategories {
			validSubcategoryIDs[sub.ID.String()] = true
			subs = append(subs, map[string]any{"id": sub.ID.String(), "name": sub.Name})
		}
		catalog = append(catalog, map[string]any{
			"id":            cat.ID.String(),
			"name":          cat.Name,
			"subcategories": subs,
		})
	}
	catalogJSON, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "No pudimos preparar el catálogo de categorías."})
		return
	}

	systemPrompt := fmt.Sprintf(aiSystemPromptTemplate, string(catalogJSON))

	tools := []services.AITool{{
		Name:        businessDraftToolName,
		Description: "Guarda o actualiza el borrador del negocio con la información recopilada hasta ahora en la conversación.",
		InputSchema: businessDraftToolSchema,
	}}

	// Herramienta forzada: así el mensaje para el dueño llega siempre (en "reply") y el borrador se actualiza en cada turno.
	reply, err := h.AI.For(services.AIUsageMeta{Feature: services.AIFeatureAsistente, UserID: optionalUser(c)}).ChatTool(systemPrompt, req.Messages, tools[0])
	if err != nil {
		// El detalle real (401 de API key inválida, endpoint/modelo mal escrito,
		// etc.) solo importa para depurar desde la consola del backend; al
		// dueño nunca le mostramos el error crudo del proveedor de IA.
		log.Println("ai: business-assistant error:", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "No pudimos hablar con el asistente. Intenta de nuevo en un momento."})
		return
	}

	resp := AIChatResponse{Reply: reply.Text}
	for _, call := range reply.ToolCalls {
		if call.Name != businessDraftToolName {
			continue
		}
		var draft AIBusinessDraft
		if err := json.Unmarshal(call.Input, &draft); err != nil {
			continue
		}
		// El modelo puede alucinar un UUID que no existe en el catálogo real:
		// nunca dejamos pasar una categoría/subcategoría inválida al frontend.
		if draft.CategoryID != "" && !validCategoryIDs[draft.CategoryID] {
			draft.CategoryID = ""
		}
		if len(draft.SubcategoryIDs) > 0 {
			filtered := make([]string, 0, len(draft.SubcategoryIDs))
			for _, id := range draft.SubcategoryIDs {
				if validSubcategoryIDs[id] {
					filtered = append(filtered, id)
				}
			}
			draft.SubcategoryIDs = filtered
		}
		if draft.ServiceMode != "in_place" && draft.ServiceMode != "delivery" && draft.ServiceMode != "both" {
			draft.ServiceMode = ""
		}
		draft.Hours = validAIHours(draft.Hours)

		if draft.Reply != "" && resp.Reply == "" {
			resp.Reply = draft.Reply
		}
		draft.Reply = ""
		if resp.Draft == nil {
			resp.Draft = &draft
		} else {
			mergeAIDraft(resp.Draft, &draft)
		}
		if draft.Ready {
			resp.Ready = true
		}
	}

	resp.Reply = strings.TrimSpace(resp.Reply)
	if resp.Reply == "" {
		resp.Reply = aiFallbackReply
	}
	c.JSON(http.StatusOK, resp)
}

// mergeAIDraft folds a later tool call's fields into the first one so the
// response always carries the latest value the model gave for each field
// (the model calling the tool more than once in the same turn is rare, but
// cheap to handle correctly).
func mergeAIDraft(dst, src *AIBusinessDraft) {
	if src.Name != "" {
		dst.Name = src.Name
	}
	if len(src.NameSuggestions) > 0 {
		dst.NameSuggestions = src.NameSuggestions
	}
	if src.Description != "" {
		dst.Description = src.Description
	}
	if src.CategoryID != "" {
		dst.CategoryID = src.CategoryID
	}
	if len(src.SubcategoryIDs) > 0 {
		dst.SubcategoryIDs = src.SubcategoryIDs
	}
	if src.ServiceMode != "" {
		dst.ServiceMode = src.ServiceMode
	}
	if len(src.Hours) > 0 {
		dst.Hours = src.Hours
	}
	if src.Ready {
		dst.Ready = true
	}
}

// AITextRequest is a request to improve/generate a short piece of copy (a
// business description or a post caption) — much simpler than the
// conversational assistant: one call in, a few ready-to-use options out.
type AITextRequest struct {
	// Kind selects which prompt we use: "business_description", "business_tagline", "post_caption" or "offer_title".
	Kind string `json:"kind" binding:"required"`
	// CurrentText is whatever the owner already wrote, if anything. May be empty.
	CurrentText string `json:"current_text"`
	// Context the model can use to make the suggestion specific instead of
	// generic — all optional.
	BusinessName string `json:"business_name"`
	CategoryName string `json:"category_name"`
	// EntityID: el negocio para el que se redacta (oferta, publicación, descripción). Vacío solo al crear el negocio.
	EntityID string `json:"entity_id"`
}

type AITextResponse struct {
	Suggestions []string `json:"suggestions"`
}

const textSuggestionsToolName = "propose_text_suggestions"

var textSuggestionsToolSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"suggestions": {
			"type": "array",
			"items": {"type": "string"},
			"minItems": 2,
			"maxItems": 3,
			"description": "2 o 3 opciones de texto, cada una lista para usar tal cual, sin numerarlas ni explicarlas."
		}
	},
	"required": ["suggestions"]
}`)

const aiTextSystemPromptBusinessDescription = `Eres un redactor publicitario ayudando a un dueño de negocio en Colombia a escribir la descripción de su perfil en Empre (una app para descubrir negocios). Escribe en español, con un tono cálido y cercano, nunca genérico ni robótico. Cada opción debe tener entre 2 y 4 frases, describir qué hace especial al negocio y dar ganas de visitarlo. No inventes datos concretos (precios, horarios, direcciones) que no te dieron.

MUY IMPORTANTE: el dueño no puede responderte preguntas, esto es una sola llamada sin conversación. Nunca respondas pidiendo más información ni hagas preguntas: con lo que te dieron (aunque sea solo el nombre del negocio, o incluso nada) escribe igual 2 o 3 opciones completas y usables, apoyándote en el nombre y/o la categoría si los tienes, o de forma genérica pero cálida si no tienes nada. Siempre llama a la herramienta "propose_text_suggestions" con 2 o 3 opciones distintas entre sí (no variaciones mínimas de la misma frase); nunca respondas solo con texto plano.`

const aiTextSystemPromptPostCaption = `Eres un redactor de redes sociales ayudando a un dueño de negocio en Colombia a escribir el texto (caption) de una publicación de fotos/video en Empre, una app estilo Instagram para descubrir negocios. Escribe en español, corto y llamativo (1 a 2 frases, máximo ~150 caracteres cada opción), con un tono cercano. No inventes datos concretos que no te dieron.

MUY IMPORTANTE: el dueño no puede responderte preguntas, esto es una sola llamada sin conversación. Nunca respondas pidiendo más información ni hagas preguntas: con lo que te dieron (aunque sea poco o nada) escribe igual 2 o 3 opciones completas y usables, genéricas pero atractivas si no tienes contexto. Siempre llama a la herramienta "propose_text_suggestions" con 2 o 3 opciones distintas entre sí; nunca respondas solo con texto plano.`

const aiTextSystemPromptOfferTitle = `Eres un redactor ayudando a un dueño de negocio en Colombia a escribir el título de una oferta en Empre (la plataforma de negocios locales). Escribe títulos claros y cortos, de máximo 40 caracteres, en español neutro y cercano. Di solo lo que la oferta es: no inventes precios, descuentos, condiciones, plazos ni productos que no estén en el texto del dueño. Sin emojis, sin signos de exclamación y sin palabras como "increíble" o "imperdible".

MUY IMPORTANTE: el dueño no puede responderte preguntas, esto es una sola llamada sin conversación. Nunca respondas pidiendo más información ni hagas preguntas: con lo que tengas, usa la herramienta para entregar las opciones.`

const aiTextSystemPromptBusinessTagline = `Eres un redactor ayudando a un dueño de negocio en Colombia a escribir la frase corta de su perfil en Empre: la línea que sale debajo del nombre en las tarjetas de «Descubre». Escribe en español cercano, de máximo 60 caracteres cada opción, que diga qué vende o qué lo hace especial (por ejemplo «Ropa, zapatos y medias para tu estilo diario»). Sin emojis, sin signos de exclamación, sin comillas y sin repetir el nombre del negocio. No inventes precios, horarios ni datos que no te dieron.

MUY IMPORTANTE: el dueño no puede responderte preguntas, esto es una sola llamada sin conversación. Nunca pidas más información: con lo que tengas (nombre, categoría, descripción) entrega 3 opciones distintas con la herramienta "propose_text_suggestions"; nunca respondas solo con texto plano.`

// ImproveText generates a few ready-to-use options for a business description
// or a post caption. Unlike BusinessAssistant this is a single request/response
// (no conversation history): the owner picks one option or asks again.
func (h *AIHandler) ImproveText(c *gin.Context) {
	if h.AI == nil || !h.AI.Enabled() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "El asistente de IA no está disponible en este momento."})
		return
	}

	var req AITextRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Redactar es de Pro y cuenta en el tope del mes, salvo la descripción del negocio que se está creando.
	var entityID *uuid.UUID
	if req.EntityID != "" {
		id, err := uuid.Parse(req.EntityID)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid", "message": "negocio inválido"})
			return
		}
		entityID = &id
	}
	var userID uuid.UUID
	if h.Ledger != nil {
		uid, ok := currentUser(c)
		if !ok {
			return
		}
		userID = uid
		if err := h.Ledger.CheckWriting(userID, entityID, req.Kind); err != nil {
			writingFail(c, err)
			return
		}
	}

	var systemPrompt string
	switch req.Kind {
	case "business_description":
		systemPrompt = aiTextSystemPromptBusinessDescription
	case "business_tagline":
		systemPrompt = aiTextSystemPromptBusinessTagline
	case "post_caption":
		systemPrompt = aiTextSystemPromptPostCaption
	case "offer_title":
		systemPrompt = aiTextSystemPromptOfferTitle
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "kind debe ser business_description, business_tagline, post_caption u offer_title"})
		return
	}

	userMsg := "Genera las opciones."
	var details []string
	if req.BusinessName != "" {
		details = append(details, fmt.Sprintf("Negocio: %s", req.BusinessName))
	}
	if req.CategoryName != "" {
		details = append(details, fmt.Sprintf("Categoría: %s", req.CategoryName))
	}
	if req.CurrentText != "" {
		details = append(details, fmt.Sprintf("Texto actual del dueño (mejóralo o inspírate en él, no lo repitas igual): %s", req.CurrentText))
	}
	if len(details) > 0 {
		userMsg = fmt.Sprintf("%s\n\n%s", userMsg, strings.Join(details, "\n"))
	}

	messages := []services.AIMessage{{Role: services.AIRoleUser, Content: userMsg}}
	tools := []services.AITool{{
		Name:        textSuggestionsToolName,
		Description: "Entrega las opciones de texto generadas.",
		InputSchema: textSuggestionsToolSchema,
	}}

	meta := services.AIUsageMeta{Feature: services.AIFeatureRedactar, EntityID: entityID}
	if userID != uuid.Nil {
		meta.UserID = &userID
	}
	reply, err := h.AI.For(meta).Chat(systemPrompt, messages, tools)
	if err != nil {
		log.Println("ai: improve-text error:", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "No pudimos generar sugerencias. Intenta de nuevo en un momento."})
		return
	}

	var resp AITextResponse
	for _, call := range reply.ToolCalls {
		if call.Name != textSuggestionsToolName {
			continue
		}
		var parsed AITextResponse
		if err := json.Unmarshal(call.Input, &parsed); err != nil {
			continue
		}
		resp.Suggestions = parsed.Suggestions
	}
	if len(resp.Suggestions) == 0 {
		// El modelo no llamó a la herramienta (p. ej. respondió con una
		// pregunta en vez de generar opciones). El dueño no puede contestarle
		// preguntas en este flujo de una sola llamada, así que en vez de
		// mostrar ese texto como si fuera una opción usable, es mejor pedirle
		// que reintente (el botón "Reintentar" ya existe en el frontend).
		log.Println("ai: improve-text no devolvió sugerencias; texto del modelo:", reply.Text)
		c.JSON(http.StatusBadGateway, gin.H{"error": "No pudimos generar sugerencias. Intenta de nuevo."})
		return
	}

	if h.Ledger != nil {
		if err := h.Ledger.RecordWriting(userID, entityID, req.Kind); err != nil {
			log.Println("ai: no se pudo anotar el uso de Redactar:", err)
		}
	}
	c.JSON(http.StatusOK, resp)
}

// writingFail traduce los cierres de Redactar: Pro (402), tope (429), negocio ajeno (403) o pedido inválido (400).
func writingFail(c *gin.Context, err error) {
	var invalid *services.InvalidError
	switch {
	case errors.As(err, &invalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid", "message": invalid.Msg})
	case errors.Is(err, services.ErrProRequired):
		c.JSON(http.StatusPaymentRequired, gin.H{"error": "pro_required", "message": "Redactar con Empre AI es de Empre Pro."})
	case errors.Is(err, services.ErrVoiceLimit):
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "voice_limit", "message": "Llegaste al tope de Empre AI de este mes. Puedes seguir escribiendo a mano."})
	case errors.Is(err, services.ErrLedgerForbidden):
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
	case errors.Is(err, services.ErrLedgerNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
	}
}

func validAIHours(rows []HourRequest) []HourRequest {
	out := make([]HourRequest, 0, len(rows))
	for _, r := range rows {
		if r.Weekday < 0 || r.Weekday > 6 {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Topes de tamaño del asistente para crear el negocio: cada turno manda la conversación completa a la IA, así que
// sin tope alguien podría mandar textos enormes (y la IA cobra por cada palabra que lee). Una conversación normal
// son 6 a 12 mensajes cortos.
const (
	assistantMaxMessages     = 40
	assistantMaxMessageRunes = 2000
	assistantMaxTotalRunes   = 20000
)

// assistantTooBig devuelve por qué la conversación es demasiado grande, o "" si cabe.
func assistantTooBig(msgs []services.AIMessage) string {
	if len(msgs) > assistantMaxMessages {
		return "La conversación es muy larga. Empieza de nuevo el asistente."
	}
	total := 0
	for _, m := range msgs {
		n := utf8.RuneCountInString(m.Content)
		if n > assistantMaxMessageRunes {
			return "Ese mensaje es muy largo. Escríbelo más corto."
		}
		total += n
	}
	if total > assistantMaxTotalRunes {
		return "La conversación es muy larga. Empieza de nuevo el asistente."
	}
	return ""
}
