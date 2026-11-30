package unifi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
)

// ErrUnsupported is returned by stores for operations the controller doesn't
// offer for that kind of object (e.g. creating a device or a site setting).
var ErrUnsupported = errors.New("unifi: operation not supported for this object type")

// Store is where one kind of object lives. Most objects are plain REST
// collections; clients, devices and site settings each use their own endpoints.
type Store interface {
	// Name describes the store in messages, e.g. "portforward" or "setting/ntp".
	Name() string
	List(ctx context.Context) ([]Object, error)
	Get(ctx context.Context, id string) (Object, error)
	Create(ctx context.Context, obj Object) (Object, error)
	// Update writes an object. full is the current object with the changes
	// applied; patch holds only the changed fields. Stores send whichever the
	// endpoint expects.
	Update(ctx context.Context, id string, full, patch Object) error
	Delete(ctx context.Context, id string) error
}

// REST returns the store for /rest/<collection>.
func (c *Client) REST(collection string) Store { return restStore{c, collection} }

type restStore struct {
	c          *Client
	collection string
}

func (s restStore) Name() string { return s.collection }
func (s restStore) List(ctx context.Context) ([]Object, error) {
	return s.c.List(ctx, s.collection)
}
func (s restStore) Get(ctx context.Context, id string) (Object, error) {
	o, err := s.c.Get(ctx, s.collection, id)
	if err != nil && getByIDRefused(err) {
		// Some legacy collections (wlangroup on Network 9+) list fine but
		// reject GET by id with api.err.InvalidObject: find it in the list.
		return getFromList(ctx, s, id)
	}
	return o, err
}

// getByIDRefused reports whether the controller refused a GET by id itself,
// as opposed to the object not existing.
func getByIDRefused(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest &&
		apiErr.Message == "api.err.InvalidObject"
}

// getFromList returns the object with id from the store's list.
func getFromList(ctx context.Context, s Store, id string) (Object, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range all {
		if o.ID() == id {
			return o, nil
		}
	}
	return nil, fmt.Errorf("%s/%s: %w", s.Name(), id, ErrNotFound)
}
func (s restStore) Create(ctx context.Context, obj Object) (Object, error) {
	return s.c.Create(ctx, s.collection, obj)
}
func (s restStore) Update(ctx context.Context, id string, full, _ Object) error {
	_, err := s.c.Update(ctx, s.collection, id, full)
	return err
}
func (s restStore) Delete(ctx context.Context, id string) error {
	return s.c.Delete(ctx, s.collection, id)
}

// Clients returns the store for client records (rest/user), which are created
// through group/user and never deleted by the operator.
func (c *Client) Clients() Store { return clientStore{restStore{c, "user"}} }

type clientStore struct{ restStore }

func (s clientStore) Create(ctx context.Context, obj Object) (Object, error) {
	return s.c.CreateClientRecord(ctx, obj)
}
func (s clientStore) Delete(context.Context, string) error { return ErrUnsupported }

// Devices returns the store for adopted devices: listed through stat/device
// (rest/device has no GET) and updated with partial PUTs on rest/device/<id>.
func (c *Client) Devices() Store { return deviceStore{c} }

type deviceStore struct{ c *Client }

func (s deviceStore) Name() string { return "device" }
func (s deviceStore) List(ctx context.Context) ([]Object, error) {
	var env envelope
	if err := s.c.do(ctx, http.MethodGet, s.c.sitePath("/stat/device"), nil, &env); err != nil {
		return nil, err
	}
	return env.Data, nil
}
func (s deviceStore) Get(ctx context.Context, id string) (Object, error) {
	return getFromList(ctx, s, id)
}
func (s deviceStore) Create(context.Context, Object) (Object, error) { return nil, ErrUnsupported }
func (s deviceStore) Update(ctx context.Context, id string, _, patch Object) error {
	// Devices carry ~160 mostly read-only fields; send only what changed.
	return s.c.do(ctx, http.MethodPut, s.c.sitePath("/rest/device/%s", id), patch, &envelope{})
}
func (s deviceStore) Delete(context.Context, string) error { return ErrUnsupported }

// Settings returns the store for one site setting (rest/setting/<key>). Each
// key holds a single object, which can only be updated.
func (c *Client) Settings(key string) Store { return settingStore{c, key} }

type settingStore struct {
	c   *Client
	key string
}

func (s settingStore) Name() string { return "setting/" + s.key }
func (s settingStore) List(ctx context.Context) ([]Object, error) {
	return s.c.List(ctx, "setting/"+s.key)
}
func (s settingStore) Get(ctx context.Context, id string) (Object, error) {
	return s.c.Get(ctx, "setting/"+s.key, id)
}
func (s settingStore) Create(context.Context, Object) (Object, error) { return nil, ErrUnsupported }
func (s settingStore) Update(ctx context.Context, id string, full, _ Object) error {
	_, err := s.c.Update(ctx, "setting/"+s.key, id, full)
	return err
}
func (s settingStore) Delete(context.Context, string) error { return ErrUnsupported }

// V2 returns the store for a collection of the v2 API
// (/v2/api/site/<site>/<collection>), e.g. "nat". v2 endpoints answer with
// bare JSON (no data/meta envelope), take the whole object on PUT, and have
// no GET by id, so Get reads the list. collection may have several segments
// ("firewall/zone"). readOnly names keys the controller reports but that are
// state, not settings (hit counters, ...): they are left out of updates.
func (c *Client) V2(collection string, readOnly ...string) Store {
	return v2Store{c, collection, readOnly}
}

type v2Store struct {
	c          *Client
	collection string
	readOnly   []string
}

func (s v2Store) path(id string) string {
	p := "/v2/api/site/" + s.c.site + "/" + s.collection
	if id != "" {
		p += "/" + id
	}
	return p
}

func (s v2Store) Name() string { return "v2/" + s.collection }
func (s v2Store) List(ctx context.Context) ([]Object, error) {
	var out []Object
	if err := s.c.do(ctx, http.MethodGet, s.path(""), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}
func (s v2Store) Get(ctx context.Context, id string) (Object, error) {
	return getFromList(ctx, s, id)
}
func (s v2Store) Create(ctx context.Context, obj Object) (Object, error) {
	var out Object
	if err := s.c.do(ctx, http.MethodPost, s.path(""), obj, &out); err != nil {
		return nil, err
	}
	if out.ID() == "" {
		return nil, &APIError{StatusCode: http.StatusOK, Code: "error", Message: "no object returned",
			Method: http.MethodPost, Path: s.path("")}
	}
	return out, nil
}
func (s v2Store) Update(ctx context.Context, id string, full, _ Object) error {
	if len(s.readOnly) > 0 {
		full = maps.Clone(full)
		for _, k := range s.readOnly {
			delete(full, k)
		}
	}
	return s.c.do(ctx, http.MethodPut, s.path(id), full, nil)
}
func (s v2Store) Delete(ctx context.Context, id string) error {
	return s.c.do(ctx, http.MethodDelete, s.path(id), nil, nil)
}

// AllSettings lists every site setting (one object per key).
func (c *Client) AllSettings(ctx context.Context) ([]Object, error) { return c.List(ctx, "setting") }

// FindIn returns the objects of a store whose string field equals value.
// MAC addresses are compared case-insensitively.
func FindIn(ctx context.Context, s Store, field, value string) ([]Object, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []Object
	for _, o := range all {
		v, _ := o[field].(string)
		if v == value || (field == "mac" && strings.EqualFold(v, value)) {
			out = append(out, o)
		}
	}
	return out, nil
}
