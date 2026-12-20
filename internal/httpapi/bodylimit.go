package httpapi

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// MaxBodyBytes is the largest request body every route but the YAML import accepts (1 MB).
const MaxBodyBytes = 1 << 20

// ImportMaxBodyBytes is the largest request body POST /api/v1/import accepts (5 MB,
// [SPEC-yaml-as-code-03]).
const ImportMaxBodyBytes = 5 << 20

// importPath is the route template of the YAML import.
const importPath = "/api/v1/import"

// bodyLimit answers 413 /problems/too-large to a request body over the route's limit, before
// authentication. The limit is ImportMaxBodyBytes for POST /api/v1/import, chosen by method and
// matched route template, and MaxBodyBytes for every other route. A declared Content-Length over
// the limit is rejected without reading the body. A body of unknown length (chunked) is read into
// memory up to the limit, so the 413 holds even on routes that never read it. A body of known
// length within the limit is wrapped in http.MaxBytesReader.
func bodyLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, detail := int64(MaxBodyBytes), "request body exceeds 1 MB"
		if c.Request.Method == http.MethodPost && c.FullPath() == importPath {
			limit, detail = ImportMaxBodyBytes, "request body exceeds 5 MB"
		}
		r := c.Request
		switch {
		case r.ContentLength > limit:
			tooLarge(c, detail)
			return
		case r.ContentLength < 0:
			body, err := io.ReadAll(http.MaxBytesReader(c.Writer, r.Body, limit))
			if err != nil {
				if maxErr := (*http.MaxBytesError)(nil); errors.As(err, &maxErr) {
					tooLarge(c, detail)
					return
				}
				c.AbortWithStatus(http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		case r.Body != nil && r.Body != http.NoBody:
			r.Body = http.MaxBytesReader(c.Writer, r.Body, limit)
		}
		c.Next()
	}
}

func tooLarge(c *gin.Context, detail string) {
	writeHTTPProblem(c.Writer, http.StatusRequestEntityTooLarge, ProblemTooLarge, detail)
	c.Abort()
}
