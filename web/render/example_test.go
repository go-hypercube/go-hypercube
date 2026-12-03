package render_test

import (
	"bytes"
	"fmt"

	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
	"github.com/go-hypercube/go-hypercube/web/render"
)

// ExampleJSON demonstrates using a renderer independently of an HTTP server.
func ExampleJSON() {
	var body bytes.Buffer
	r := render.JSON{Codec: jsoncodec.Stdlib{}, Data: map[string]string{"name": "Ada"}}
	if err := r.Render(&body); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(body.String())
	// Output: {"name":"Ada"}
}
