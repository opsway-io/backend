package cmd

import (
	"os"
	"testing"
)

// docs/openapi.json is generated from the router; regenerate it with
// `go run . api_list --openapi docs/openapi.json` after changing routes.
func TestCommittedOpenAPIMatchesRoutes(t *testing.T) {
	want, err := hubOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatal("docs/openapi.json is out of date: run `go run . api_list --openapi docs/openapi.json`")
	}
}
