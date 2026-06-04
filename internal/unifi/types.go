// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package unifi

import "encoding/json"

// envelope is the common UniFi Access response wrapper: {"code":"SUCCESS","data":...}.
type envelope struct {
	Code string          `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

type userData struct {
	ID        string `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Email     string `json:"user_email"`
	Status    string `json:"status"`
}

type createUserRequest struct {
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Email     string `json:"user_email,omitempty"`
}

type statusRequest struct {
	Status string `json:"status"`
}

type policyRequest struct {
	AccessPolicyIDs []string `json:"access_policy_ids"`
}
