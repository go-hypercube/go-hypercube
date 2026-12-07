package web

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-playground/validator/v10"
)

// Violation preserves a validation rule without retaining submitted field values.
type Violation struct {
	// Code is the stable validator tag.
	Code string `json:"code"`
	// Param supplies the rule's configured constraint, such as a minimum length.
	Param string `json:"param,omitempty"`
}

// FieldError contains a stable rule code and text rendered for the current request.
type FieldError struct {
	// Code identifies the failed validation rule independently of its language.
	Code string `json:"code"`
	// Message is the translated explanation of the failure.
	Message string `json:"message"`
}

// ValidationError maps request field paths to unrendered validation failures.
type ValidationError struct {
	// Fields preserves nested JSON/schema paths and the failed rules for each field.
	Fields map[string][]Violation
}

// Error returns a stable diagnostic summary independent of display language.
func (e *ValidationError) Error() string { return "validation failed" }

// Validate checks a struct or pointer using validation tags and the request context.
// Field paths prefer JSON names, then schema names, then Go names. Invalid validator
// inputs return wrapped errors rather than user-visible validation failures.
func (c *Context) Validate(value any) error {
	err := c.server.validator.StructCtx(c.Request.Context(), value)
	if err == nil {
		return nil
	}
	var fields validator.ValidationErrors
	if !errors.As(err, &fields) {
		return fmt.Errorf("validate request: %w", err)
	}
	out := map[string][]Violation{}
	for _, failure := range fields {
		field := validationPath(reflect.ValueOf(value), failure.StructNamespace())
		out[field] = append(out[field], Violation{Code: failure.Tag(), Param: failure.Param()})
	}
	return &ValidationError{Fields: out}
}

// localizeViolations renders every failure before writing any response bytes.
func (c *Context) localizeViolations(fields map[string][]Violation) (map[string][]FieldError, error) {
	out := make(map[string][]FieldError, len(fields))
	for field, violations := range fields {
		for _, violation := range violations {
			data := map[string]any{"Field": field, "Param": violation.Param, "Rule": violation.Code}
			message, err := c.T(i18n.Message{ID: "validation." + violation.Code, Data: data})
			if errors.Is(err, i18n.ErrMessageNotFound) {
				message, err = c.T(i18n.Message{ID: "validation.invalid", Data: data})
			}
			if err != nil {
				return nil, err
			}
			out[field] = append(out[field], FieldError{Code: violation.Code, Message: message})
		}
	}
	return out, nil
}
