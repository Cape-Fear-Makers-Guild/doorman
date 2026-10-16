// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cfmakers/doorman/internal/unifi"
)

func TestActiveUsersSkipsInactiveAndSorts(t *testing.T) {
	users := []unifi.User{
		{FirstName: "Zed", LastName: "Young", Status: unifi.StatusActive},
		{FirstName: "Old", LastName: "Gone", Status: unifi.StatusDeactivated},
		{FirstName: "Ann", LastName: "adams", Status: unifi.StatusActive},
		{FirstName: "Pat", LastName: "Pending", Status: "PENDING"},
	}
	active, skipped := activeUsers(users)
	if skipped != 2 {
		t.Errorf("skipped = %d, want 2", skipped)
	}
	if len(active) != 2 || active[0].FirstName != "Ann" || active[1].FirstName != "Zed" {
		t.Errorf("active = %+v", active)
	}
}

func TestExportRoundTrip(t *testing.T) {
	users := []unifi.User{{
		FirstName: "Jane", LastName: "Doe", Email: "jane@example.com",
		EmployeeNumber: "42", OnboardTime: 1689150139, Status: unifi.StatusActive,
		PINCode:  json.RawMessage(`{"token":"abc"}`),
		NFCCards: []unifi.NFCCard{{ID: "100001", Token: "secret-hash", Type: "ua_card"}},
	}, {
		FirstName: "Sam", LastName: "Lee", Status: unifi.StatusActive,
	}}
	var buf bytes.Buffer
	if err := writeUsers(&buf, users); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "yes,100001,no") {
		t.Errorf("info columns missing:\n%s", buf.String())
	}
	rows, err := readUsers(&buf)
	if err != nil {
		t.Fatalf("readUsers: %v", err)
	}
	want := []Row{
		{Line: 2, Email: "jane@example.com", FirstName: "Jane", LastName: "Doe", EmployeeNumber: "42", OnboardTime: 1689150139},
		{Line: 3, FirstName: "Sam", LastName: "Lee"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v", rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
}

func TestWriteNFCOmitsTokens(t *testing.T) {
	var buf bytes.Buffer
	users := []unifi.User{{FirstName: "Jane", LastName: "Doe", Email: "j@x",
		NFCCards: []unifi.NFCCard{{ID: "100001", Token: "secret-hash", Alias: "fob", Type: "ua_card"}}}}
	if err := writeNFC(&buf, users); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "secret-hash") {
		t.Error("token leaked into worklist")
	}
	if !strings.Contains(buf.String(), "Jane Doe,j@x,100001,fob,ua_card") {
		t.Errorf("got:\n%s", buf.String())
	}
}

func TestReadUsers(t *testing.T) {
	const header = "email,first_name,last_name,employee_number,onboard_time,pin\n"
	tests := []struct {
		name    string
		csv     string
		wantErr string // substring; "" means success
		wantPIN string
	}{
		{name: "valid pin with leading zero", csv: header + "a@x,A,B,,,0123\n", wantPIN: "0123"},
		{name: "blank pin", csv: header + "a@x,A,B,,,\n"},
		{name: "excel BOM and extra columns", csv: "\uFEFF" + strings.TrimSuffix(header, "\n") + ",notes\na@x,A,B,,,1234,hi\n", wantPIN: "1234"},
		{name: "short pin", csv: header + "a@x,A,B,,,123\n", wantErr: "stripped leading zeros"},
		{name: "long pin", csv: header + "a@x,A,B,,,123456789\n", wantErr: "want 4–8"},
		{name: "non-digit pin", csv: header + "a@x,A,B,,,12a4\n", wantErr: "only digits"},
		{name: "duplicate email", csv: header + "a@x,A,B,,,\nA@X,C,D,,,\n", wantErr: "already used on line 2"},
		{name: "missing name", csv: header + "a@x,A,,,,\n", wantErr: "required"},
		{name: "bad onboard", csv: header + "a@x,A,B,,soon,\n", wantErr: "unix timestamp"},
		{name: "missing column", csv: "email,first_name,last_name\n", wantErr: `missing column "pin"`},
		{name: "blank rows skipped", csv: header + ",,,,,\na@x,A,B,,,\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, err := readUsers(strings.NewReader(tt.csv))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("readUsers: %v", err)
			}
			if len(rows) != 1 || rows[0].PIN != tt.wantPIN {
				t.Errorf("rows = %+v, want one row with PIN %q", rows, tt.wantPIN)
			}
		})
	}
}

func TestReadUsersErrorsNeverEchoPIN(t *testing.T) {
	_, err := readUsers(strings.NewReader("email,first_name,last_name,employee_number,onboard_time,pin\na@x,A,B,,,98a\n"))
	if err == nil || strings.Contains(err.Error(), "98a") {
		t.Errorf("err = %v", err)
	}
}
