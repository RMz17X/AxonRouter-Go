package dashboard

import "testing"

func TestFoldTopLevelOAuthFields(t *testing.T) {
	dataMap := map[string]any{}
	req := createConnectionRequest{
		Provider:     "minimax-code-global",
		AuthType:     "oauth",
		AccessToken:  "mmoat_acc",
		RefreshToken: "mmort_ref",
		TokenType:    "Bearer",
		Email:        "u@example.com",
		ExpiresIn:    3600,
		ExpiresAt:    "2026-12-03T16:00:00Z",
	}
	foldTopLevelOAuthFields(dataMap, &req)

	if dataMap["accessToken"] != "mmoat_acc" || dataMap["apiKey"] != "mmoat_acc" {
		t.Fatalf("unexpected accessToken/apiKey: %+v", dataMap)
	}
	if dataMap["refreshToken"] != "mmort_ref" {
		t.Fatalf("dataMap[refreshToken] = %v, want mmort_ref", dataMap["refreshToken"])
	}
	if dataMap["expiresAt"] != "2026-12-03T16:00:00Z" || dataMap["expiresIn"] != 3600 {
		t.Fatalf("unexpected expiry fields: %+v", dataMap)
	}

	// Nested data values must win over top-level defaults.
	nested := map[string]any{"refreshToken": "nested_ref", "expiresAt": "nested_exp"}
	foldTopLevelOAuthFields(nested, &req)
	if nested["refreshToken"] != "nested_ref" || nested["expiresAt"] != "nested_exp" {
		t.Fatalf("nested fields were overwritten: %+v", nested)
	}
}
