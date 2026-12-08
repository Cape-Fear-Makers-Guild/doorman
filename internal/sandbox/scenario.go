// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package sandbox

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// Scenario is a declarative starting point for the sandbox: the state of the
// fake Wix, Google, and UniFi, and optionally member rows to preload into an
// empty database. Most scenarios describe the world person by person (People),
// which keeps the systems consistent with each other; the per-system sections
// are for records that belong to no person, or for odd shapes People can't
// express.
//
// Dates are relative to the sandbox clock (ends_in_days), so a scenario stays
// meaningful whatever day it is loaded.
type Scenario struct {
	// Description says what the scenario sets up and what to try with it.
	Description string `json:"description"`
	// Clock starts the fake clock at this RFC 3339 time. Empty starts it at
	// the real time.
	Clock string `json:"clock,omitempty"`
	// Settings are the configuration the scenario expects. An env var that is
	// set wins over the scenario.
	Settings Settings `json:"settings"`

	People []Person `json:"people,omitempty"`

	Wix    WixSection    `json:"wix,omitempty"`
	Google GoogleSection `json:"google,omitempty"`
	Unifi  UnifiSection  `json:"unifi,omitempty"`
	// Members are raw member rows to preload. People with a "member" block
	// add to these.
	Members []MemberRow `json:"members,omitempty"`
}

// Settings mirrors the subset of config.Config a scenario may set. Nil and
// empty mean "use the sandbox default".
type Settings struct {
	WorkspaceDomain     string   `json:"workspace_domain,omitempty"`
	BaseAccessPolicyID  string   `json:"base_access_policy_id,omitempty"`
	GoogleImpersonate   string   `json:"google_impersonate,omitempty"`
	WixSiteID           string   `json:"wix_site_id,omitempty"`
	GoogleRoles         []string `json:"google_roles,omitempty"`
	GoogleProvisioning  *bool    `json:"google_provisioning,omitempty"`
	WelcomeEmail        *bool    `json:"welcome_email,omitempty"`
	MaxSuspendPerPass   *int     `json:"max_suspend_per_pass,omitempty"`
	MaxProvisionPerPass *int     `json:"max_provision_per_pass,omitempty"`
	EndingSoonDays      *int     `json:"ending_soon_days,omitempty"`
	// Waivers turns on the fake WaiverForever. Default: on when any person
	// has a waiver block.
	Waivers *bool `json:"waivers,omitempty"`
	// WaiverPINSync is WAIVER_PIN_SYNC: apply door PINs from waivers.
	// Default off, as in production.
	WaiverPINSync *bool `json:"waiver_pin_sync,omitempty"`
}

// Sandbox defaults for Settings.
const (
	DefaultDomain        = "sandbox.example"
	DefaultPolicyID      = "policy-members"
	DefaultPolicyName    = "Members"
	DefaultWixSiteID     = "sandbox-site"
	defaultImpersonateAt = "doorman-admin@"
)

// withDefaults fills unset settings with the sandbox defaults.
func (s Settings) withDefaults() Settings {
	if s.WorkspaceDomain == "" {
		s.WorkspaceDomain = DefaultDomain
	}
	if s.BaseAccessPolicyID == "" {
		s.BaseAccessPolicyID = DefaultPolicyID
	}
	if s.GoogleImpersonate == "" {
		s.GoogleImpersonate = defaultImpersonateAt + s.WorkspaceDomain
	}
	if s.WixSiteID == "" {
		s.WixSiteID = DefaultWixSiteID
	}
	return s
}

// Person is one human across the systems. Each block present puts them in
// that system; a missing block leaves them out of it. Keys default from the
// name, and ids derive from the key, so People need no ids at all.
type Person struct {
	// Key names the person for references (a dependent's sponsor) and seeds
	// their ids. Default: "first-last", lowercased.
	Key   string `json:"key,omitempty"`
	First string `json:"first"`
	Last  string `json:"last"`
	// Email is their personal email: Wix login, Google recovery address,
	// UniFi email, and member row personal email, unless a block overrides
	// it.
	Email string `json:"email,omitempty"`

	Wix    *PersonWix    `json:"wix,omitempty"`
	Google *PersonGoogle `json:"google,omitempty"`
	Unifi  *PersonUnifi  `json:"unifi,omitempty"`
	Member *PersonMember `json:"member,omitempty"`
	// Waiver is a waiver the person signed in WaiverForever.
	Waiver *PersonWaiver `json:"waiver,omitempty"`
}

// PersonWaiver is a signed WaiverForever waiver.
type PersonWaiver struct {
	// First and Last override the name signed on the waiver (a typo, a
	// nickname).
	First string `json:"first,omitempty"`
	Last  string `json:"last,omitempty"`
	// Email overrides the email given on the waiver.
	Email string `json:"email,omitempty"`
	// SignedDaysAgo is when it was signed. Default 30.
	SignedDaysAgo *int `json:"signed_days_ago,omitempty"`
	// Age is the signer's age in years on the day they signed. Default 30.
	Age *int `json:"age,omitempty"`
	// DOB is "" for a date of birth derived from Age, or "unreadable" for a
	// date of birth doorman can't parse.
	DOB string `json:"dob,omitempty"`
	// PIN is the PIN as typed on the form. Default "".
	PIN string `json:"pin,omitempty"`
	// Status is approved (default), pending, or revoked.
	Status string `json:"status,omitempty"`
	// Address is the signer's street address, only ever held in the fake.
	Address string `json:"address,omitempty"`
	// Minors are the minors listed on the waiver.
	Minors []WaiverMinor `json:"minors,omitempty"`
}

// WaiverMinor is a minor listed on a waiver.
type WaiverMinor struct {
	First string `json:"first"`
	Last  string `json:"last"`
	// Age is the minor's age in years today (by the sandbox clock).
	Age int `json:"age"`
}

// PersonWix is a person's Wix member and pricing-plan order.
type PersonWix struct {
	Plan string `json:"plan,omitempty"` // default "Maker Membership"
	// Status is the order status: ACTIVE (default), CANCELED, PAUSED,
	// ENDED, or "none" for a Wix member with no order at all.
	Status string `json:"status,omitempty"`
	// Contacts are extra Wix contact emails, after the login email.
	Contacts []string `json:"contacts,omitempty"`
	// EndsInDays sets the order's end date relative to the clock (negative
	// is in the past). Omitted: open-ended for ACTIVE/PAUSED, 30 days ago
	// for CANCELED/ENDED.
	EndsInDays *int `json:"ends_in_days,omitempty"`
}

// PersonGoogle is a person's Workspace account.
type PersonGoogle struct {
	// Email is the Workspace address. Default: first initial + last name at
	// the workspace domain, lowercased.
	Email     string `json:"email,omitempty"`
	Suspended bool   `json:"suspended,omitempty"`
}

// PersonUnifi is a person's UniFi Access door user.
type PersonUnifi struct {
	// Email overrides the door user's email (e.g. an org-domain address, or
	// "-" for none) to set up drift.
	Email string `json:"email,omitempty"`
	// Status is ACTIVE (default) or DEACTIVATED.
	Status string `json:"status,omitempty"`
	// NoPolicy leaves the base access policy off the user.
	NoPolicy bool `json:"no_policy,omitempty"`
	// Access is the access method: "pin" (default), "nfc", "touch_pass",
	// or "none".
	Access string `json:"access,omitempty"`
	// PIN is the door PIN the user already has, as six digits (implies
	// access "pin"). Like the real console, the fake refuses to give
	// anyone else the same PIN: use it to try a waiver PIN that's taken.
	PIN string `json:"pin,omitempty"`
	// Groups names the UniFi user groups the person is in.
	Groups []string `json:"groups,omitempty"`
}

// PersonMember is a person's row in doorman's own database, linked to
// whichever of the systems above the person is in.
type PersonMember struct {
	// ManagedBy defaults to "wix" when the person has a Wix block, else
	// "manual".
	ManagedBy string `json:"managed_by,omitempty"`
	// Status defaults to "active".
	Status string `json:"status,omitempty"`
	// Sponsor is the Key of the sponsoring person (family dependents).
	Sponsor string `json:"sponsor,omitempty"`
	// Unlinked leaves out the named system ids ("google", "unifi"), for a
	// row whose account exists but isn't linked.
	Unlinked []string `json:"unlinked,omitempty"`
	// WelcomePending marks the welcome email as not yet sent.
	WelcomePending bool `json:"welcome_pending,omitempty"`
}

// WixSection holds raw Wix records.
type WixSection struct {
	Members []WixMember `json:"members,omitempty"`
	Orders  []WixOrder  `json:"orders,omitempty"`
}

// WixMember is a raw Wix member.
type WixMember struct {
	ID    string `json:"id"`
	First string `json:"first"`
	Last  string `json:"last"`
	Email string `json:"email"`
}

// WixOrder is a raw Wix pricing-plan order.
type WixOrder struct {
	ID             string     `json:"id"`
	SubscriptionID string     `json:"subscription_id,omitempty"`
	Buyer          string     `json:"buyer"` // Wix member id
	Plan           string     `json:"plan"`
	Status         string     `json:"status"`
	EndsInDays     *int       `json:"ends_in_days,omitempty"`
	EndDate        *time.Time `json:"end_date,omitempty"` // absolute, wins over EndsInDays
	// BadEndDate is an end date as Wix might send it that doesn't parse. The
	// order then has no end date, as the real client leaves it.
	BadEndDate string `json:"bad_end_date,omitempty"`
}

// GoogleSection holds raw Workspace accounts.
type GoogleSection struct {
	Users []GoogleUser `json:"users,omitempty"`
}

// GoogleUser is a raw Workspace account.
type GoogleUser struct {
	ID            string `json:"id,omitempty"`
	Email         string `json:"email"`
	First         string `json:"first,omitempty"`
	Last          string `json:"last,omitempty"`
	RecoveryEmail string `json:"recovery_email,omitempty"`
	Suspended     bool   `json:"suspended,omitempty"`
}

// UnifiSection holds raw UniFi Access state.
type UnifiSection struct {
	// Policies are extra access policies besides the base one (which always
	// exists, named "Members").
	Policies []Policy    `json:"policies,omitempty"`
	Groups   []Group     `json:"groups,omitempty"`
	Users    []UnifiUser `json:"users,omitempty"`
}

// Policy is a UniFi access policy.
type Policy struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Group is a UniFi user group. Role gives it the base access policy, which
// is what makes its members role members.
type Group struct {
	ID       string   `json:"id,omitempty"` // default "group-<name>"
	Name     string   `json:"name"`
	Role     bool     `json:"role,omitempty"`
	Policies []string `json:"policies,omitempty"` // extra policy ids
}

// UnifiUser is a raw door user.
type UnifiUser struct {
	ID       string   `json:"id"`
	First    string   `json:"first,omitempty"`
	Last     string   `json:"last,omitempty"`
	Email    string   `json:"email,omitempty"`
	Status   string   `json:"status,omitempty"`   // default ACTIVE
	Policies []string `json:"policies,omitempty"` // policy ids
	Access   string   `json:"access,omitempty"`   // as PersonUnifi.Access
	Groups   []string `json:"groups,omitempty"`   // group names
}

// MemberRow is a raw row for doorman's database.
type MemberRow struct {
	ID             string `json:"id,omitempty"` // default: generated
	WixMemberID    string `json:"wix_member_id,omitempty"`
	GoogleEmail    string `json:"google_email,omitempty"`
	GoogleUserID   string `json:"google_user_id,omitempty"`
	UnifiUserID    string `json:"unifi_user_id,omitempty"`
	First          string `json:"first"`
	Last           string `json:"last"`
	PersonalEmail  string `json:"personal_email,omitempty"`
	PlanName       string `json:"plan_name,omitempty"`
	ManagedBy      string `json:"managed_by"`
	SponsorID      string `json:"sponsor_id,omitempty"` // a MemberRow ID
	GoogleFromRole bool   `json:"google_from_role,omitempty"`
	Status         string `json:"status,omitempty"` // default active
	WelcomePending bool   `json:"welcome_pending,omitempty"`
}

// MirrorScenario is the reserved scenario name that builds the fake world from
// the database itself (see Mirror) instead of from a file.
const MirrorScenario = "mirror"

//go:embed scenarios/*.json
var builtin embed.FS

// Builtin lists the embedded scenario names, sorted.
func Builtin() []string {
	entries, _ := builtin.ReadDir("scenarios")
	var names []string
	for _, e := range entries {
		names = append(names, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(names)
	return names
}

// Load reads a scenario by built-in name ("default", "empty", …) or by file
// path. A name with a slash or a .json suffix is a path.
func Load(nameOrPath string) (*Scenario, error) {
	var (
		raw []byte
		err error
	)
	if strings.ContainsRune(nameOrPath, '/') || strings.HasSuffix(nameOrPath, ".json") {
		raw, err = os.ReadFile(nameOrPath)
	} else {
		raw, err = builtin.ReadFile(path.Join("scenarios", nameOrPath+".json"))
		if err != nil {
			return nil, fmt.Errorf("unknown sandbox scenario %q (built-in: %s, %s, or a path to a .json file)",
				nameOrPath, strings.Join(Builtin(), ", "), MirrorScenario)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read sandbox scenario: %w", err)
	}
	return Parse(raw)
}

// Parse decodes a scenario, rejecting unknown fields so a typo in a
// hand-written scenario is an error rather than a silently ignored key.
func Parse(raw []byte) (*Scenario, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var sc Scenario
	if err := dec.Decode(&sc); err != nil {
		return nil, fmt.Errorf("parse sandbox scenario: %w", err)
	}
	if sc.Clock != "" {
		if _, err := time.Parse(time.RFC3339, sc.Clock); err != nil {
			return nil, fmt.Errorf("sandbox scenario clock %q: want RFC 3339: %w", sc.Clock, err)
		}
	}
	return &sc, nil
}

// StartTime is the scenario's clock start, zero for "now".
func (sc *Scenario) StartTime() time.Time {
	t, _ := time.Parse(time.RFC3339, sc.Clock)
	return t
}
