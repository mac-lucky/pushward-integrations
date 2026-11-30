package rootroute

import (
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/mac-lucky/pushward-integrations/relay/internal/humautil"
	"github.com/mac-lucky/pushward-integrations/relay/internal/overrides"
)

// Document adds POST / to api's OpenAPI document. The Router serves it in
// front of the mux, so the operation is documented only, never registered.
func Document(api huma.API) {
	reg := api.OpenAPI().Components.Schemas
	response := reg.Schema(reflect.TypeOf(humautil.WebhookResponse{}.Body), true, "WebhookResponseBody")
	problem := reg.Schema(reflect.TypeFor[huma.ErrorModel](), true, "ErrorModel")
	maxSourceLen := 32 // the universal route's limit on ?source=
	api.OpenAPI().AddOperation(&huma.Operation{
		OperationID: "post-root-webhook",
		Method:      http.MethodPost,
		Path:        "/",
		Summary:     "Receive any webhook",
		Description: "Takes a webhook from any service. A payload recognised as one of the relay's providers, " +
			"from its headers (the Radarr, Sonarr and Prowlarr User-Agent; Gitea and Forgejo " +
			"Actions events) or its body, is handled exactly as if it had been posted to that " +
			"provider's route. Anything else goes to the universal route: a payload a preset " +
			"knows is mapped the way the preset says, anything else becomes a notification; with " +
			"that route off, it gets 404.",
		Tags:     []string{"Root"},
		Security: []map[string][]string{{"bearerAuth": {}}},
		// The overrides pass through to whichever route handles the request.
		Parameters: append([]*huma.Param{{
			Name:        "source",
			In:          "query",
			Description: "Names the sending service for the universal route: its notifications are grouped under it, and one with no title of its own is titled after it",
			Schema:      &huma.Schema{Type: huma.TypeString, MaxLength: &maxSourceLen, Pattern: "^[a-z0-9-]*$"},
		}}, overrides.Params()...),
		RequestBody: &huma.RequestBody{
			Required: true,
			Content: map[string]*huma.MediaType{
				"application/json": {Schema: &huma.Schema{Type: huma.TypeObject, AdditionalProperties: true}},
			},
		},
		Responses: map[string]*huma.Response{
			"200": {
				Description: "OK",
				Content:     map[string]*huma.MediaType{"application/json": {Schema: response}},
			},
			"default": {
				Description: "Error",
				Content:     map[string]*huma.MediaType{"application/problem+json": {Schema: problem}},
			},
		},
	})
}
