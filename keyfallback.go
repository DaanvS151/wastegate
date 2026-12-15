package main

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// keyFallback authorizes storage requests with the Microsoft Entra sign-in and,
// when Azure refuses it for want of a data role (AuthorizationPermissionMismatch),
// with the account key, if the sign-in may read the keys: Owner, Contributor,
// Storage Account Contributor and the like: a role that can read the keys can
// read the data anyway. Once the key has been needed it is used from then on.
// The key is read through Resource Manager when first needed, kept in memory
// for this connection only, and never written anywhere.
type keyFallback struct {
	bearer   policy.Policy
	account  string
	getKey   func(ctx context.Context) (string, error)
	onSwitch func() // called once, when the key is first used

	once   sync.Once
	key    *sharedKeyPolicy
	mu     sync.Mutex // guards keyErr once the key has been tried
	keyErr error
	on     atomic.Bool
	dead   atomic.Bool // the account refused the key: don't offer it again
	gate   sync.Mutex  // one request finds out whether the key works; the rest wait for its answer
}

func (k *keyFallback) Do(req *policy.Request) (*http.Response, error) {
	if k.on.Load() {
		return k.key.Do(req)
	}
	resp, err := k.bearer.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden || resp.Header.Get("x-ms-error-code") != "AuthorizationPermissionMismatch" {
		return resp, err
	}
	if k.dead.Load() || !k.load(req.Raw().Context()) {
		return resp, err
	}
	k.gate.Lock()
	defer k.gate.Unlock()
	if k.dead.Load() {
		return resp, err
	}
	// The sign-in has no data role here, but may use the key: ask again with it.
	if rerr := req.RewindBody(); rerr != nil {
		return resp, err
	}
	if k.on.Load() { // another request found the key works meanwhile
		resp.Body.Close()
		return k.key.Do(req)
	}
	resp2, err2 := k.key.Do(req)
	if err2 == nil && resp2.StatusCode == http.StatusForbidden {
		// The account turns key access off (Resource Manager's view of it can lag),
		// or a firewall refuses the key too: the sign-in's refusal is the answer.
		if k.dead.CompareAndSwap(false, true) {
			why := errKeyAccessOff
			if code := resp2.Header.Get("x-ms-error-code"); code != "KeyBasedAuthenticationNotPermitted" {
				why = errors.New("the account refused its key too (" + code + ")")
			}
			k.mu.Lock()
			k.keyErr = why
			k.mu.Unlock()
		}
		resp2.Body.Close()
		return resp, err
	}
	resp.Body.Close()
	if err2 == nil && k.on.CompareAndSwap(false, true) && k.onSwitch != nil {
		k.onSwitch()
	}
	return resp2, err2
}

// load reads the key once; it says whether there is one to use.
func (k *keyFallback) load(ctx context.Context) bool {
	k.once.Do(func() {
		if k.getKey == nil {
			k.keyErr = errors.New("no Resource Manager access to this account")
			return
		}
		key, err := k.getKey(context.WithoutCancel(ctx))
		if err == nil {
			k.key, err = newSharedKeyPolicy(k.account, key)
		}
		k.mu.Lock()
		k.keyErr = err
		k.mu.Unlock()
	})
	return k.key != nil
}

// usingKey says whether requests now go with the account key.
func (k *keyFallback) usingKey() bool { return k != nil && k.on.Load() }

// why says why the key couldn't be used, once it was tried.
func (k *keyFallback) why() error {
	if k == nil || k.on.Load() {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.keyErr
}

var errKeyAccessOff = errors.New("the account turns key access off")

// errListRefused marks a scan that couldn't list the account's containers.
var errListRefused = errors.New("the account refused to list its containers")

// keyRefusal says, for a refused scan, why the account key couldn't stand in.
func keyRefusal(why error) string {
	switch {
	case errors.Is(why, errKeyAccessOff):
		return "The account key can't stand in either: this account turns key access off, so only a data role works."
	case statusOf(why) == http.StatusForbidden:
		return "The account key can't stand in either: your role can't read the keys (Owner, Contributor and Storage Account Contributor can), so only a data role works."
	}
	return "The account key couldn't be read to stand in: " + shortErr(why)
}

// listKeys reads a storage account's first key through Resource Manager. It
// needs Microsoft.Storage/storageAccounts/listkeys/action (Owner, Contributor,
// Storage Account Contributor, Reader and Data Access).
func (a *armClient) listKeys(ctx context.Context, id string) (string, error) {
	var out struct {
		Keys []struct {
			Value string `json:"value"`
		} `json:"keys"`
	}
	if err := a.call(ctx, http.MethodPost, armBase+id+"/listKeys?api-version=2023-05-01", nil, &out); err != nil {
		return "", err
	}
	for _, k := range out.Keys {
		if k.Value != "" {
			return k.Value, nil
		}
	}
	return "", errors.New("the account returned no keys")
}
