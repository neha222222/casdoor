// Copyright 2026 The Casdoor Authors. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package object

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/casdoor/casdoor/util"
)

const (
	jumpCloudDefaultHost = "console.jumpcloud.com"
	jumpCloudPageSize    = 100
	jumpCloudMaxRetries  = 3
	jumpCloudMaxWait     = 30 * time.Second
)

// JumpCloudSyncerProvider implements SyncerProvider for JumpCloud API-based syncers
type JumpCloudSyncerProvider struct {
	Syncer *Syncer
}

type JumpCloudUser struct {
	Id            string `json:"_id"`
	Username      string `json:"username"`
	Email         string `json:"email"`
	DisplayName   string `json:"displayname"`
	FirstName     string `json:"firstname"`
	LastName      string `json:"lastname"`
	JobTitle      string `json:"jobTitle"`
	Department    string `json:"department"`
	Company       string `json:"company"`
	Location      string `json:"location"`
	EmployeeId    string `json:"employeeIdentifier"`
	Created       string `json:"created"`
	State         string `json:"state"`
	Suspended     bool   `json:"suspended"`
	AccountLocked bool   `json:"account_locked"`
	PhoneNumbers  []struct {
		Type   string `json:"type"`
		Number string `json:"number"`
	} `json:"phoneNumbers"`
	Addresses []struct {
		Type          string `json:"type"`
		StreetAddress string `json:"streetAddress"`
		Locality      string `json:"locality"`
		Region        string `json:"region"`
		PostalCode    string `json:"postalCode"`
		Country       string `json:"country"`
	} `json:"addresses"`
}

type jumpCloudUserList struct {
	Results []*JumpCloudUser `json:"results"`
}

type JumpCloudGroup struct {
	Id   string `json:"id"`
	Name string `json:"name"`
}

type jumpCloudGraphObject struct {
	Id   string `json:"id"`
	Type string `json:"type"`
}

// InitAdapter initializes the JumpCloud syncer (no database adapter needed)
func (p *JumpCloudSyncerProvider) InitAdapter() error {
	return nil
}

// AddUser adds a new user to JumpCloud (not supported for read-only API)
func (p *JumpCloudSyncerProvider) AddUser(user *OriginalUser) (bool, error) {
	return false, fmt.Errorf("adding users to JumpCloud is not supported")
}

// UpdateUser updates an existing user in JumpCloud (not supported for read-only API)
func (p *JumpCloudSyncerProvider) UpdateUser(user *OriginalUser) (bool, error) {
	return false, fmt.Errorf("updating users in JumpCloud is not supported")
}

// TestConnection tests the JumpCloud API connection
func (p *JumpCloudSyncerProvider) TestConnection() error {
	users := jumpCloudUserList{}
	return p.get("/api/systemusers", 0, 1, &users)
}

// Close closes any open connections (no-op for JumpCloud API-based syncer)
func (p *JumpCloudSyncerProvider) Close() error {
	return nil
}

func (p *JumpCloudSyncerProvider) get(path string, skip int, limit int, target interface{}) error {
	if p.Syncer.Password == "" {
		return fmt.Errorf("API key (password field) is required for JumpCloud syncer")
	}

	// EU organizations have their own console host
	host := strings.TrimPrefix(strings.TrimPrefix(p.Syncer.Host, "https://"), "http://")
	host = strings.TrimSuffix(host, "/")
	if host == "" {
		host = jumpCloudDefaultHost
	}

	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	query.Set("skip", strconv.Itoa(skip))
	// A stable order keeps users from being skipped or repeated between pages
	if path == "/api/systemusers" {
		query.Set("sort", "_id")
	}
	apiUrl := fmt.Sprintf("https://%s%s?%s", host, path, query.Encode())

	client := p.Syncer.getHttpClient()
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequest("GET", apiUrl, nil)
		if err != nil {
			return err
		}

		req.Header.Set("x-api-key", p.Syncer.Password)
		req.Header.Set("Accept", "application/json")
		// Only needed by keys that manage several organizations
		if p.Syncer.User != "" {
			req.Header.Set("x-org-id", p.Syncer.User)
		}

		resp, err := client.Do(req)
		if err != nil {
			return err
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}

		if resp.StatusCode == http.StatusTooManyRequests && attempt < jumpCloudMaxRetries {
			time.Sleep(getJumpCloudRetryDelay(resp.Header.Get("Retry-After"), attempt))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("failed to get %s from JumpCloud: status=%d, body=%s", path, resp.StatusCode, string(body))
		}

		return json.Unmarshal(body, target)
	}
}

func getJumpCloudRetryDelay(retryAfter string, attempt int) time.Duration {
	delay := time.Duration(1<<attempt) * time.Second
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds >= 0 {
		delay = time.Duration(seconds) * time.Second
	}
	if delay > jumpCloudMaxWait {
		delay = jumpCloudMaxWait
	}
	return delay
}

// GetOriginalUsers retrieves all users from JumpCloud
func (p *JumpCloudSyncerProvider) GetOriginalUsers() ([]*OriginalUser, error) {
	// A partial membership would take groups, and the access they grant, away from users
	userGroups, err := p.getUserGroupsMap()
	if err != nil {
		return nil, err
	}

	originalUsers := []*OriginalUser{}
	for skip := 0; ; skip += jumpCloudPageSize {
		page := jumpCloudUserList{}
		err := p.get("/api/systemusers", skip, jumpCloudPageSize, &page)
		if err != nil {
			return nil, err
		}

		for _, user := range page.Results {
			originalUser := p.jumpCloudUserToOriginalUser(user)
			originalUser.Groups = append(originalUser.Groups, userGroups[user.Id]...)
			originalUsers = append(originalUsers, originalUser)
		}
		if len(page.Results) < jumpCloudPageSize {
			return originalUsers, nil
		}
	}
}

func (p *JumpCloudSyncerProvider) jumpCloudUserToOriginalUser(jumpCloudUser *JumpCloudUser) *OriginalUser {
	user := &OriginalUser{
		Id:          jumpCloudUser.Id,
		Name:        jumpCloudUser.Username,
		DisplayName: jumpCloudUser.DisplayName,
		FirstName:   jumpCloudUser.FirstName,
		LastName:    jumpCloudUser.LastName,
		Email:       jumpCloudUser.Email,
		Title:       jumpCloudUser.JobTitle,
		Affiliation: jumpCloudUser.Company,
		Location:    jumpCloudUser.Location,
		CreatedTime: jumpCloudUser.Created,
		IsForbidden: jumpCloudUser.Suspended || jumpCloudUser.AccountLocked || jumpCloudUser.State == "SUSPENDED",
		Address:     []string{},
		Properties:  map[string]string{},
		Groups:      []string{},
	}

	if user.DisplayName == "" {
		user.DisplayName = strings.TrimSpace(fmt.Sprintf("%s %s", user.FirstName, user.LastName))
	}
	if user.CreatedTime == "" {
		user.CreatedTime = util.GetCurrentTime()
	}

	for _, phone := range jumpCloudUser.PhoneNumbers {
		if phone.Number == "" {
			continue
		}
		if user.Phone == "" || phone.Type == "mobile" {
			user.Phone = phone.Number
		}
		if phone.Type == "mobile" {
			break
		}
	}

	if len(jumpCloudUser.Addresses) > 0 {
		address := jumpCloudUser.Addresses[0]
		for _, candidate := range jumpCloudUser.Addresses {
			if candidate.Type == "work" {
				address = candidate
				break
			}
		}
		for _, part := range []string{address.StreetAddress, address.Locality, address.Region, address.PostalCode, address.Country} {
			if part != "" {
				user.Address = append(user.Address, part)
			}
		}
	}

	if jumpCloudUser.Department != "" {
		user.Properties["department"] = jumpCloudUser.Department
	}
	if jumpCloudUser.EmployeeId != "" {
		user.Properties["employeeId"] = jumpCloudUser.EmployeeId
	}

	return user
}

func (p *JumpCloudSyncerProvider) getJumpCloudGroups() ([]*JumpCloudGroup, error) {
	groups := []*JumpCloudGroup{}
	for skip := 0; ; skip += jumpCloudPageSize {
		page := []*JumpCloudGroup{}
		err := p.get("/api/v2/usergroups", skip, jumpCloudPageSize, &page)
		if err != nil {
			return nil, err
		}

		groups = append(groups, page...)
		if len(page) < jumpCloudPageSize {
			return groups, nil
		}
	}
}

// GetOriginalGroups retrieves all user groups from JumpCloud
func (p *JumpCloudSyncerProvider) GetOriginalGroups() ([]*OriginalGroup, error) {
	groups, err := p.getJumpCloudGroups()
	if err != nil {
		return nil, err
	}

	// The ID is the name, as display names can hold characters that a group name cannot
	originalGroups := []*OriginalGroup{}
	for _, group := range groups {
		originalGroups = append(originalGroups, &OriginalGroup{
			Id:          group.Id,
			Name:        group.Id,
			DisplayName: group.Name,
		})
	}
	return originalGroups, nil
}

func (p *JumpCloudSyncerProvider) getGraphObjectIds(path string, objectType string) ([]string, error) {
	ids := []string{}
	for skip := 0; ; skip += jumpCloudPageSize {
		page := []*jumpCloudGraphObject{}
		err := p.get(path, skip, jumpCloudPageSize, &page)
		if err != nil {
			return nil, err
		}

		for _, object := range page {
			if object.Type == objectType {
				ids = append(ids, object.Id)
			}
		}
		if len(page) < jumpCloudPageSize {
			return ids, nil
		}
	}
}

// getUserGroupsMap reads the members of each group, which takes far fewer requests than reading the groups of each user
func (p *JumpCloudSyncerProvider) getUserGroupsMap() (map[string][]string, error) {
	groups, err := p.getJumpCloudGroups()
	if err != nil {
		return nil, err
	}

	userGroups := map[string][]string{}
	for _, group := range groups {
		userIds, err := p.getGraphObjectIds(fmt.Sprintf("/api/v2/usergroups/%s/membership", url.PathEscape(group.Id)), "user")
		if err != nil {
			return nil, err
		}

		groupId := util.GetId(p.Syncer.Organization, group.Id)
		for _, userId := range userIds {
			userGroups[userId] = append(userGroups[userId], groupId)
		}
	}
	return userGroups, nil
}

// GetOriginalUserGroups retrieves the group IDs that a user belongs to
func (p *JumpCloudSyncerProvider) GetOriginalUserGroups(userId string) ([]string, error) {
	return p.getGraphObjectIds(fmt.Sprintf("/api/v2/users/%s/memberof", url.PathEscape(userId)), "user_group")
}
