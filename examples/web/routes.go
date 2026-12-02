package main

import "github.com/go-hypercube/go-hypercube/web"

func webRoutes(r *web.Router) {
	r.Redirect("/", "/contact", 302)
	r.Get("/contact", showContact).Name("contact")
	r.Post("/contact", storeContact).Name("contact.store")
}

func apiRoutes(r *web.Router) {
	r.Get("/users/{id}", func(c *web.Context) error { return c.JSON(200, map[string]string{"id": c.Param("id")}) }).Name("users.show")
}
func showContact(c *web.Context) error { return c.View("contact", nil) }
func storeContact(c *web.Context) error {
	if err := c.FlashInput("name", "email"); err != nil {
		return err
	}
	var input struct {
		Name  string `schema:"name" validate:"required"`
		Email string `schema:"email" validate:"required,email"`
	}
	if err := c.BindAndValidate(&input); err != nil {
		return err
	}
	session, err := c.Session()
	if err != nil {
		return err
	}
	session.Flash("notice", "Thanks, "+input.Name+". Your form was accepted.")
	return c.RedirectRoute("contact", nil)
}
