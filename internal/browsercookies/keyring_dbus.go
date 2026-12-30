//go:build !windows && !darwin

package browsercookies

import (
	"context"
	"os/exec"
	"time"

	"github.com/godbus/dbus/v5"
)

const dbusSecretService = "org.freedesktop.secrets"

const dbusSecretObject = "/org/freedesktop/secrets"

const dbusCollectionPath = "/org/freedesktop/secrets/collection/login"

const dbusLookupTimeout = 20 * time.Second

func platformKeyringSecret(ctx context.Context, app string) string {
	if secret := secretToolLookup(ctx, app); secret != "" {
		return secret
	}
	return dbusKeyringSecret(ctx, app)
}

func secretToolLookup(ctx context.Context, app string) string {
	ctx, cancel := context.WithTimeout(ctx, dbusLookupTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "secret-tool", "lookup", "application", app).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

func dbusKeyringSecret(ctx context.Context, app string) string {
	ctx, cancel := context.WithTimeout(ctx, dbusLookupTimeout)
	defer cancel()

	// The shared session bus, not a private one: a private connection asks
	// the bus for a name of its own, and that handshake does not come back
	// on every bus, which leaves the lookup hanging.
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return ""
	}
	defer func() { _ = conn.Close() }()

	secretObject := conn.Object(dbusSecretService, dbus.ObjectPath(dbusSecretObject))

	// A session is needed before an item's secret can be unsealed. The
	// "plain" algorithm sends the secret as it is, over the session bus,
	// which is the same transport the keyring already uses.
	var output dbus.Variant
	var sessionPath dbus.ObjectPath
	call := secretObject.CallWithContext(ctx, "org.freedesktop.Secret.Service.OpenSession",
		0, "plain", dbus.MakeVariant(""))
	if call.Err != nil {
		return ""
	}
	if err := call.Store(&output, &sessionPath); err != nil {
		return ""
	}
	if sessionPath == "" {
		return ""
	}

	items, err := searchItems(ctx, conn, sessionPath, app)
	if err != nil {
		return ""
	}
	for _, item := range items {
		if secret := readItemSecret(ctx, conn, sessionPath, item); secret != "" {
			return secret
		}
	}
	return ""
}

func searchItems(ctx context.Context, conn *dbus.Conn, session dbus.ObjectPath, app string) ([]dbus.ObjectPath, error) {
	collection := conn.Object(dbusSecretService, dbus.ObjectPath(dbusCollectionPath))
	var result []dbus.ObjectPath
	call := collection.CallWithContext(ctx, "org.freedesktop.Secret.Collection.SearchItems", 0, map[string]string{})
	if call.Err != nil {
		return nil, call.Err
	}
	if err := call.Store(&result); err != nil {
		return nil, err
	}

	var matching []dbus.ObjectPath
	for _, item := range result {
		attributes, err := itemAttributes(ctx, conn, item)
		if err != nil {
			continue
		}
		if attributesBelongTo(attributes, app) {
			matching = append(matching, item)
		}
	}
	return matching, nil
}

func itemAttributes(ctx context.Context, conn *dbus.Conn, item dbus.ObjectPath) (map[string]string, error) {
	object := conn.Object(dbusSecretService, item)
	var attributes map[string]string
	call := object.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0,
		"org.freedesktop.Secret.Item", "Attributes")
	if call.Err != nil {
		return nil, call.Err
	}
	if err := call.Store(&attributes); err != nil {
		return nil, err
	}
	return attributes, nil
}

func attributesBelongTo(attributes map[string]string, app string) bool {
	for _, key := range []string{"application", "app_id"} {
		if value, ok := attributes[key]; ok && value == app {
			return true
		}
	}
	return false
}

func readItemSecret(ctx context.Context, conn *dbus.Conn, session, item dbus.ObjectPath) string {
	object := conn.Object(dbusSecretService, item)
	var secret []interface{}
	call := object.CallWithContext(ctx, "org.freedesktop.Secret.Item.GetSecret", 0, session)
	if call.Err != nil {
		return ""
	}
	if err := call.Store(&secret); err != nil {
		return ""
	}
	if len(secret) < 3 {
		return ""
	}
	bytes, ok := secret[2].([]byte)
	if !ok {
		return ""
	}
	return string(bytes)
}
