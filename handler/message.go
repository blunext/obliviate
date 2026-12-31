package handler

import (
	"cmp"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"text/template"

	"obliviate/logs"

	"obliviate/app"
	"obliviate/config"
	"obliviate/handler/webModels"
	"obliviate/i18n"
	"obliviate/repository/model"
)

const (
	jsonErrMsg       = "input json error"
	emptyBody        = "empty body post, no json expected"
	maxSaveBodySize  = 256 * 1024 * 6 // ~1.5MB: accounts for base64 encoding (~33% overhead) + JSON structure
	maxSmallBodySize = 1024           // for Read/Delete endpoints (hash + public key)
	// costFactor is the scrypt logN of password messages (0 means no password) and must match
	// CONSTANTS.costFactor in web/src/routes/Commons.js; ±1 is accepted, so it can be changed
	// by one step without breaking browsers that still have the previous frontend cached
	costFactor = 15
)

func ProcessTemplate(config *config.Configuration, publicKey string) http.HandlerFunc {

	// json encodes values that may contain characters not allowed in a raw JSON string, e.g. HTML.
	// It takes any, so a missing key renders as null instead of failing the template.
	funcs := template.FuncMap{"json": func(v any) (string, error) {
		b, err := json.Marshal(v)
		return string(b), err
	}}

	// variables.json is embedded in the binary, so it is parsed once in every environment
	t := template.Must(template.New("variables.json").Funcs(funcs).ParseFS(config.EmbededStaticFiles, "variables.json"))

	translation := i18n.NewTranslation()

	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		slog.InfoContext(ctx, "ProcessTemplate Handler")

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Vary", "Accept-Language")

		// the translation is cached and shared between requests, so it is copied before adding the key
		data := maps.Clone(translation.GetTranslation(ctx, r.Header.Get("Accept-Language")))
		data["PublicKey"] = publicKey
		err := t.Execute(w, data)
		if err != nil {
			slog.ErrorContext(ctx, "Could not execute the template", logs.Error, err, logs.TemplateData, data)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
	}
}

// countryCode returns the visitor's country for statistics. CF-IPCountry does not reach the app through the
// Cloudflare Worker proxy, so the Worker sends the country in X-Country.
func countryCode(r *http.Request) string {
	return cmp.Or(r.Header.Get("CF-IPCountry"), r.Header.Get("X-Country"))
}

// validHash reports whether hash is what the frontend sends: the padded base64 of a 64-byte SHA-512. The length is
// checked first, because the decoder skips new lines and would accept input of any size.
func validHash(hash string) bool {
	if len(hash) != base64.StdEncoding.EncodedLen(sha512.Size) {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(hash)
	return err == nil && len(decoded) == sha512.Size
}

func Save(app *app.App) http.HandlerFunc {

	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		slog.InfoContext(ctx, "Save handler...")

		r.Body = http.MaxBytesReader(w, r.Body, maxSaveBodySize)
		defer r.Body.Close() //nolint:errcheck
		if r.Body == nil {
			finishRequestWithErr(ctx, w, emptyBody, http.StatusBadRequest, app.Config.ProdEnv)
			return
		}

		data := webModels.SaveRequest{}
		err := json.NewDecoder(r.Body).Decode(&data)
		switch {
		case err != nil:
			finishRequestWithErr(ctx, w, jsonErrMsg, http.StatusBadRequest, app.Config.ProdEnv)
		case len(data.Message) == 0 || len(data.Message) > 256*1024*4:
			finishRequestWithErr(ctx, w, fmt.Sprintf("Message len is wrong = %d", len(data.Message)), http.StatusBadRequest, app.Config.ProdEnv)
		case len(data.TransmissionNonce) == 0:
			finishRequestWithErr(ctx, w, "TransmissionNonce is empty", http.StatusBadRequest, app.Config.ProdEnv)
		case len(data.Hash) == 0:
			finishRequestWithErr(ctx, w, "Hash is empty", http.StatusBadRequest, app.Config.ProdEnv)
		case !validHash(data.Hash):
			finishRequestWithErr(ctx, w, "Hash is not valid", http.StatusBadRequest, app.Config.ProdEnv)
		case len(data.TransmissionNonce) != 24:
			finishRequestWithErr(ctx, w, "TransmissionNonce length is wrong !=24", http.StatusBadRequest, app.Config.ProdEnv)
		case len(data.PublicKey) != 32:
			finishRequestWithErr(ctx, w, "PublicKey length is wrong !=32", http.StatusBadRequest, app.Config.ProdEnv)
		case data.CostFactor != 0 && (data.CostFactor < costFactor-1 || data.CostFactor > costFactor+1):
			finishRequestWithErr(ctx, w, fmt.Sprintf("CostFactor is out of range = %d", data.CostFactor), http.StatusBadRequest, app.Config.ProdEnv)
		default:
			ctx := context.WithValue(ctx, config.AcceptLanguage, r.Header.Get("Accept-Language"))
			ctx = context.WithValue(ctx, config.CountryCode, countryCode(r))
			err = app.ProcessSave(ctx, data)
			if errors.Is(err, model.ErrMessageExists) {
				finishRequestWithWarn(ctx, w, "Message already exists", http.StatusConflict, app.Config.ProdEnv)
				return
			}
			if err != nil {
				finishRequestWithErr(ctx, w, fmt.Sprintf("Cannot process input message, err: %v", err), http.StatusBadRequest, app.Config.ProdEnv)
				return
			}
			setStatusAndHeader(w, http.StatusOK, app.Config.ProdEnv)
			//nolint:errcheck
			w.Write([]byte("[]"))
		}
	}
}

func Read(app *app.App) http.HandlerFunc {

	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		slog.InfoContext(ctx, "Read handler")

		r.Body = http.MaxBytesReader(w, r.Body, maxSmallBodySize)
		defer r.Body.Close() //nolint:errcheck
		if r.Body == nil {
			finishRequestWithErr(ctx, w, emptyBody, http.StatusBadRequest, app.Config.ProdEnv)
			return
		}

		data := webModels.ReadRequest{}
		err := json.NewDecoder(r.Body).Decode(&data)
		switch {
		case err != nil:
			finishRequestWithErr(ctx, w, jsonErrMsg, http.StatusBadRequest, app.Config.ProdEnv)
		case len(data.Hash) == 0:
			finishRequestWithErr(ctx, w, "Hash not found", http.StatusBadRequest, app.Config.ProdEnv)
		case !validHash(data.Hash):
			finishRequestWithErr(ctx, w, "Hash is not valid", http.StatusBadRequest, app.Config.ProdEnv)
		case len(data.PublicKey) == 0:
			finishRequestWithErr(ctx, w, "PublicKey not found", http.StatusBadRequest, app.Config.ProdEnv)
		case len(data.PublicKey) != 32:
			finishRequestWithErr(ctx, w, "PublicKey length is wrong !=32", http.StatusBadRequest, app.Config.ProdEnv)
		default:
			encrypted, costFactor, err := app.ProcessRead(ctx, data)
			if err != nil {
				finishRequestWithErr(ctx, w, fmt.Sprintf("Cannot process read message, err: %v", err), http.StatusBadRequest, app.Config.ProdEnv)
				return
			}
			if encrypted == nil {
				// not found
				finishRequestWithWarn(ctx, w, "Message not found", http.StatusNotFound, app.Config.ProdEnv)
				return
			}

			message := webModels.ReadResponse{Message: encrypted, CostFactor: costFactor}

			setStatusAndHeader(w, http.StatusOK, app.Config.ProdEnv)
			//nolint:errcheck
			w.Write(jsonFromStruct(ctx, message))
		}
	}
}

func Delete(app *app.App) http.HandlerFunc {

	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		slog.InfoContext(ctx, "Delete Handler")

		r.Body = http.MaxBytesReader(w, r.Body, maxSmallBodySize)
		defer r.Body.Close() //nolint:errcheck
		if r.Body == nil {
			finishRequestWithErr(ctx, w, emptyBody, http.StatusBadRequest, app.Config.ProdEnv)
			return
		}

		data := webModels.DeleteRequest{}
		err := json.NewDecoder(r.Body).Decode(&data)
		if err != nil {
			finishRequestWithErr(ctx, w, jsonErrMsg, http.StatusBadRequest, app.Config.ProdEnv)
			return
		}
		if len(data.Hash) == 0 {
			finishRequestWithErr(ctx, w, "Hash is empty", http.StatusBadRequest, app.Config.ProdEnv)
			return
		}

		if !validHash(data.Hash) {
			finishRequestWithErr(ctx, w, "Hash is not valid", http.StatusBadRequest, app.Config.ProdEnv)
			return
		}

		if err := app.ProcessDelete(ctx, data.Hash); err != nil {
			// the frontend repeats the request after an error
			finishRequestWithErr(ctx, w, fmt.Sprintf("Cannot process delete message, err: %v", err), http.StatusInternalServerError, app.Config.ProdEnv)
			return
		}

		setStatusAndHeader(w, http.StatusOK, app.Config.ProdEnv)
		//nolint:errcheck
		w.Write([]byte("[]"))
	}
}

func Expired(app *app.App) http.HandlerFunc {

	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		slog.InfoContext(ctx, "Expired handler")

		if err := app.ProcessDeleteExpired(ctx); err != nil {
			slog.ErrorContext(ctx, "delete expired error", logs.Error, err.Error())
			setStatusAndHeader(w, http.StatusInternalServerError, app.Config.ProdEnv)
		} else {
			setStatusAndHeader(w, http.StatusOK, app.Config.ProdEnv)
		}
		//nolint:errcheck
		w.Write([]byte("[]"))
	}
}
