# Explicit API resources

Resource helpers require a mapper selecting a dedicated response DTO. They never
reflect over a model, copy fields automatically, load relationships, or fall back
to serializing the source. `One` returns `{"data": ...}`, `Many` returns
`{"data": [...]}`, and `Paginated` adds `"page":{"has_more":...,"next_cursor":...}`.
Empty collections encode as `[]`; terminal pages omit next_cursor.

```go
type UserResource struct {
    ID int64 `json:"id"`
    Name string `json:"name"`
}
func projectUser(ctx context.Context, user User) (UserResource, error) {
    return UserResource{ID: user.ID, Name: user.Name}, nil
}

// Standard encoding, without an application or HTTP server:
doc, err := resource.One(ctx, user, projectUser)
if err != nil { return err }
return json.NewEncoder(w).Encode(doc)
```

With Hypercube HTTP, finish projection before calling JSON so errors can be
rendered by the existing server error handler:

```go
doc, err := resource.Paginated(c.Request.Context(), page, projectUser)
if err != nil { return err }
return c.JSON(http.StatusOK, doc)
```

The server's selected JSON codec encodes the resulting DTOs. Resource helpers
need no app, database, or web dependency. `Router.APIResource` registers REST
routes; it does not select response fields.

Mappers receive the caller's context for request-specific authorization. Helpers
run synchronously in order, stop at the first error/cancellation, preserve error
identity, and return a zero envelope on failure. Panics remain application panics.
A nil mapper is an error even for an empty collection. Load relationships in the
application before mapping to avoid one database query per item.

Explicit projection is an allowlist chosen by your application. Returning a
source model or embedding it in a response DTO can still expose its exported
fields. Explicitly map nested relationships as well, and apply authorization
before selecting protected fields.

See [the standalone SQL example](../examples/data-helpers/README.md).
