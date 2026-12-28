package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/rest/controllers"
	"github.com/opsway-io/backend/pkg/hubsdk"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

//nolint:gochecknoglobals
var generateCmd = &cobra.Command{
	Use: "api_list",
	Run: runGenerate,
}

//nolint:gochecknoinits
func init() {
	generateCmd.Flags().String("openapi", "", "write the route-level OpenAPI document to this file instead of listing routes")
	rootCmd.AddCommand(generateCmd)
}

type Route struct {
	Method string
	Path   string
}

// newRouteEcho registers every Hub route on a bare Echo instance, without
// backing services, so routes can be listed and documented.
func newRouteEcho() *echo.Echo {
	e := echo.New()

	controllers.Register(
		e,
		logrus.NewEntry(logrus.New()),
		nil, // oauth config
		nil, // auth config
		nil, // cookie service
		nil, // authentication service
		nil, // user service
		nil, // team service
		nil, // billing service
		nil, // api key service
		nil, // email sender
		nil, // postgres
		nil, // redis
		products.NewRegistry(nil, ""),
		false,
		"", controllers.Delivery{},
	)

	hubsdk.RegisterOpenAPI(e, "Opsway Hub API", "1.0.0")
	return e
}

// hubOpenAPI renders the route-level OpenAPI document for Hub.
func hubOpenAPI() ([]byte, error) {
	rec := httptest.NewRecorder()
	newRouteEcho().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	return append(out, '\n'), err
}

func runGenerate(cmd *cobra.Command, args []string) {
	if path, _ := cmd.Flags().GetString("openapi"); path != "" {
		doc, err := hubOpenAPI()
		if err != nil {
			logrus.WithError(err).Fatal("failed to build OpenAPI document")
		}
		if err := os.WriteFile(path, doc, 0o644); err != nil {
			logrus.WithError(err).Fatal("failed to write OpenAPI document")
		}
		return
	}
	e := newRouteEcho()

	var routes []Route
	for _, route := range e.Routes() {
		if !isAllowedMethod(route.Method) {
			continue
		}

		if strings.Contains(route.Name, "labstack/echo") {
			continue
		}

		routes = append(routes, Route{
			Method: route.Method,
			Path:   route.Path,
		})
	}

	// sort based on path
	sort.Slice(routes, func(i, j int) bool {
		return routes[i].Path < routes[j].Path
	})

	printRoutes(routes)
}

var allowedMethods = []string{
	echo.GET,
	echo.POST,
	echo.PUT,
	echo.DELETE,
	echo.PATCH,
	echo.HEAD,
	echo.OPTIONS,
}

func isAllowedMethod(method string) bool {
	for _, m := range allowedMethods {
		if m == method {
			return true
		}
	}

	return false
}

func printRoutes(routes []Route) {
	for _, route := range routes {
		fmt.Printf("%-10s %s\n", route.Method, route.Path)
	}
}
