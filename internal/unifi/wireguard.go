package unifi

import (
	"context"
	"maps"
	"net/http"
)

// WireGuardPeers returns the store for the peers of one WireGuard server
// network (/v2/api/site/<site>/wireguard/<networkId>/users). server resolves
// the network's id; it is called once, on first use. An error from it that
// means the server is gone should wrap ErrNotFound, so deleting a peer whose
// server has gone with it succeeds.
//
// The endpoints answer with bare JSON and only take batches: create is a
// POST of [peer] to .../users/batch, update a PUT of [whole peer] to the same
// path, delete a POST of [id] to .../users/batch_delete. There is no GET by
// id, so Get reads the list.
func (c *Client) WireGuardPeers(server func(context.Context) (string, error)) Store {
	return &wireguardPeerStore{c: c, server: server}
}

type wireguardPeerStore struct {
	c         *Client
	server    func(context.Context) (string, error)
	networkID string
}

func (s *wireguardPeerStore) path(ctx context.Context, suffix string) (string, error) {
	if s.networkID == "" {
		id, err := s.server(ctx)
		if err != nil {
			return "", err
		}
		s.networkID = id
	}
	return "/v2/api/site/" + s.c.site + "/wireguard/" + s.networkID + "/users" + suffix, nil
}

// body is what a write sends for obj: the peer bound to its server, with
// allowed_ips a list ([] rather than null, which the controller rejects).
func (s *wireguardPeerStore) body(obj Object) Object {
	obj = maps.Clone(obj)
	obj["network_id"] = s.networkID
	if obj["allowed_ips"] == nil {
		obj["allowed_ips"] = []string{}
	}
	return obj
}

func (s *wireguardPeerStore) Name() string { return "v2/wireguard/users" }

func (s *wireguardPeerStore) List(ctx context.Context) ([]Object, error) {
	p, err := s.path(ctx, "")
	if err != nil {
		return nil, err
	}
	var out []Object
	if err := s.c.do(ctx, http.MethodGet, p, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *wireguardPeerStore) Get(ctx context.Context, id string) (Object, error) {
	return getFromList(ctx, s, id)
}

func (s *wireguardPeerStore) Create(ctx context.Context, obj Object) (Object, error) {
	p, err := s.path(ctx, "/batch")
	if err != nil {
		return nil, err
	}
	obj = s.body(obj)
	delete(obj, "_id")
	var out []Object
	if err := s.c.do(ctx, http.MethodPost, p, []Object{obj}, &out); err != nil {
		return nil, err
	}
	if len(out) != 1 || out[0].ID() == "" {
		return nil, &APIError{StatusCode: http.StatusOK, Code: "error", Message: "no peer returned",
			Method: http.MethodPost, Path: p}
	}
	return out[0], nil
}

// Update sends the whole peer. full is the controller's copy with the changes
// applied, so it carries the preshared_key the controller returned: a PUT
// without the key deletes a stored one.
func (s *wireguardPeerStore) Update(ctx context.Context, id string, full, _ Object) error {
	p, err := s.path(ctx, "/batch")
	if err != nil {
		return err
	}
	obj := s.body(full)
	obj["_id"] = id
	return s.c.do(ctx, http.MethodPut, p, []Object{obj}, nil)
}

func (s *wireguardPeerStore) Delete(ctx context.Context, id string) error {
	p, err := s.path(ctx, "/batch_delete")
	if err != nil {
		return err
	}
	return s.c.do(ctx, http.MethodPost, p, []string{id}, nil)
}
