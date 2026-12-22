package rt_test

import (
	"context"
	"net/http"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

func langContext(r *http.Request) context.Context { return lang.With(r.Context(), lang.Spanish) }
