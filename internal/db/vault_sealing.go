package db

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"slices"

	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
)

func (r *Repo) sealConnectionData(ctx context.Context, id, data string) (string, error) {
	if !r.sealingEnabled() || data == "" {
		return data, nil
	}
	fields, ok := decodeObject(data)
	if !ok {
		return data, nil
	}
	sealedAny := false
	for _, slot := range SealedSlots {
		payload, taken := takeSlotFields(fields, slot)
		if !taken {
			continue
		}
		// If slot is SlotSecret, also check if there are nested providerSpecificData secret fields to include in the same secret slot payload!
		if slot == SlotSecret {
			if psd, ok := fields["providerSpecificData"].(map[string]any); ok {
				if payload == nil {
					payload = make(map[string]any)
				}
				for _, name := range providerSpecificSecretFields {
					if s, ok := psd[name].(string); ok && s != "" {
						payload["nested.providerSpecificData."+name] = s
						delete(psd, name)
					}
				}
			}
			r.mergeExistingSecretSlot(id, payload)
		}

		encoded, err := json.Marshal(payload)
		if err != nil {
			return data, fmt.Errorf("seal connection %s/%s: marshal: %w", id, slot, err)
		}
		wrapped, ciphertext, err := r.Vault().Seal(string(encoded))
		if err != nil {
			return data, fmt.Errorf("seal connection %s/%s: %w", id, slot, err)
		}
		if err = r.SetConnectionSealed(ctx, id, slot, wrapped, ciphertext); err != nil {
			return data, err
		}
		// Redact exactly the sealed fields
		for name := range payload {
			if len(name) > 28 && name[:28] == "nested.providerSpecificData." {
				// already deleted from psd above
				continue
			}
			delete(fields, name)
		}
		sealedAny = true
	}

	// If there are unsealed nested providerSpecificData secret fields, merge them into SlotSecret
	if psd, ok := fields["providerSpecificData"].(map[string]any); ok {
		nestedPayload := make(map[string]any)
		for _, name := range providerSpecificSecretFields {
			if s, ok := psd[name].(string); ok && s != "" {
				nestedPayload["nested.providerSpecificData."+name] = s
				delete(psd, name)
			}
		}
		if len(nestedPayload) > 0 {
			r.mergeExistingSecretSlot(id, nestedPayload)
			encoded, err := json.Marshal(nestedPayload)
			if err != nil {
				return data, fmt.Errorf("seal connection %s/nested: marshal: %w", id, err)
			}
			wrapped, ciphertext, err := r.Vault().Seal(string(encoded))
			if err != nil {
				return data, fmt.Errorf("seal connection %s/nested: %w", id, err)
			}
			if err = r.SetConnectionSealed(ctx, id, SlotSecret, wrapped, ciphertext); err != nil {
				return data, err
			}
			sealedAny = true
		}
	}

	if !sealedAny {
		return data, nil
	}
	redacted, err := json.Marshal(fields)
	if err != nil {
		return data, fmt.Errorf("seal connection %s: marshal redacted: %w", id, err)
	}
	return string(redacted), nil
}

// mergeExistingSecretSlot copies previously sealed SlotSecret keys into dst
// only when dst does not already supply a replacement value.
func (r *Repo) mergeExistingSecretSlot(id string, dst map[string]any) {
	secretWrapped, secretCt, _, _ := r.GetConnectionSealed(id, SlotSecret)
	if secretWrapped == "" || secretCt == "" {
		return
	}
	plain, err := r.Vault().Open(secretWrapped, secretCt)
	if err != nil {
		return
	}
	existingDecoded, ok := decodeObject(plain)
	if !ok {
		return
	}
	for k, v := range existingDecoded {
		if _, exists := dst[k]; !exists {
			dst[k] = v
		}
	}
}

// openConnectionData re-injects the sealed credentials into a data payload. A
// slot that fails to decrypt is left sealed and logged, and the payload is
// still returned with whatever did open — one bad row must never take the other
// connections down with it, and the row keeps its ciphertext for a later retry
// once the right key is back.
func (r *Repo) openConnectionData(id, data string, sealed [6]string) string {
	v := r.Vault()
	if v == nil {
		return data
	}
	fields, ok := decodeObject(data)
	if !ok {
		return data
	}
	opened := false
	for i, slot := range SealedSlots {
		wrapped, ciphertext := sealed[i*2], sealed[i*2+1]
		if wrapped == "" || ciphertext == "" {
			continue
		}
		plain, err := v.Open(wrapped, ciphertext)
		if err != nil {
			log.Warn("vault", "sealed credential could not be opened; row left untouched",
				"conn", id, "slot", slot, "error", err)
			continue
		}
		decoded, ok := decodeObject(plain)
		if !ok {
			log.Warn("vault", "sealed payload is not an object; row left untouched",
				"conn", id, "slot", slot)
			continue
		}
		for k, val := range decoded {
			if len(k) > 28 && k[:28] == "nested.providerSpecificData." {
				fieldName := k[28:]
				psd, ok := fields["providerSpecificData"].(map[string]any)
				if !ok {
					psd = make(map[string]any)
					fields["providerSpecificData"] = psd
				}
				psd[fieldName] = val
			} else {
				fields[k] = val
			}
		}
		opened = true
	}
	if !opened {
		return data
	}
	merged, err := json.Marshal(fields)
	if err != nil {
		return data
	}
	return string(merged)
}

// connSecretFields returns the whitelisted credential names present in a data
// payload with a non-empty string value (including nested providerSpecificData secret fields).
func connSecretFields(data string) []string {
	fields, ok := decodeObject(data)
	if !ok {
		return nil
	}
	var found []string
	for _, slot := range SealedSlots {
		for _, name := range slotFields[slot] {
			if s, ok := fields[name].(string); ok && s != "" {
				found = append(found, name)
			}
		}
	}
	if psd, ok := fields["providerSpecificData"].(map[string]any); ok {
		for _, name := range providerSpecificSecretFields {
			if s, ok := psd[name].(string); ok && s != "" {
				found = append(found, "providerSpecificData."+name)
			}
		}
	}
	return found
}

// takeSlotFields reports the non-empty string credentials for one slot.
func takeSlotFields(fields map[string]any, slot string) (payload map[string]any, taken bool) {
	for name, value := range fields {
		s, isString := value.(string)
		if !isString || s == "" || !slices.Contains(slotFields[slot], name) {
			continue
		}
		if payload == nil {
			payload = make(map[string]any, len(slotFields[slot]))
		}
		payload[name] = value
	}
	return payload, payload != nil
}

// decodeObject parses a JSON object payload. Anything else (empty, a scalar, a
// list, malformed) returns ok=false so the caller leaves the row alone rather
// than mangling a shape it does not understand.
func decodeObject(raw string) (map[string]any, bool) {
	if raw == "" {
		return nil, false
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(raw), &fields); err != nil || fields == nil {
		return nil, false
	}
	return fields, true
}

// hydrate re-injects sealed credentials into a connection's data payload.
//
// It costs one extra SELECT per row and only when the vault is enabled; a
// plaintext install reads exactly as before. The sealed columns may be absent
// on a database built by an older fixture, which is why a failed query
// degrades to "no sealed credentials" instead of failing the read.
func (r *Repo) hydrate(conn *models.ProviderConnection) {
	if conn == nil || !r.sealingEnabled() {
		return
	}
	conn.Data = r.openConnectionData(conn.ID, conn.Data, r.sealedPairFor(conn.ID))
}

// sealedPairFor reads all three sealed column pairs for one row.
func (r *Repo) sealedPairFor(id string) (sealed [6]string) {
	row := r.db.QueryRowContext(context.Background(), `SELECT `+sealedColumns+` FROM providerConnections WHERE id = ? LIMIT 1`, id)
	if err := row.Scan(&sealed[0], &sealed[1], &sealed[2], &sealed[3], &sealed[4], &sealed[5]); err != nil {
		return [6]string{}
	}
	return sealed
}

// sealOnWrite moves any plaintext credential in data into the sealed columns
// and returns the payload to store. Writers call it once the row exists, so a
// create is insert-then-seal and an update is seal-then-write. A vault-less
// install gets data back unchanged and issues no statement at all.
func (r *Repo) sealOnWrite(ctx context.Context, id, data string) (string, error) {
	return r.sealConnectionData(ctx, id, data)
}

// sealedColumnsUpdate is the fixed SET list that writes every sealed column pair
// in one statement, in slot order. A writer that seals prepares all three pairs
// up front so the row's sealed state can be persisted in the same guarded
// UPDATE as the JSON payload it belongs to.
const sealedColumnsUpdate = `secretWrappedDEK = ?, secretCiphertext = ?, tokenWrappedDEK = ?, tokenCiphertext = ?, refreshWrappedDEK = ?, refreshCiphertext = ?`

// rawConnectionSnapshot reads a row's stored data and sealed column pairs
// without hydrating, so a caller can pin the exact on-disk state a guarded
// UPDATE was prepared against. A missing row returns an error.
func (r *Repo) rawConnectionSnapshot(ctx context.Context, id string) (data string, sealed [6]string, err error) {
	row := r.db.QueryRowContext(ctx, `SELECT data, `+sealedColumns+` FROM providerConnections WHERE id = ? LIMIT 1`, id)
	if err = row.Scan(&data, &sealed[0], &sealed[1], &sealed[2], &sealed[3], &sealed[4], &sealed[5]); err != nil {
		return "", [6]string{}, err
	}
	return data, sealed, nil
}

// preparedSeal is the write-free result of sealing a payload: the redacted JSON
// to store in data and the three sealed column pairs to store alongside it.
// prepareSeal performs no database writes, so a caller can revalidate the row
// and persist the result in one guarded statement.
type preparedSeal struct {
	data       string
	sealedPair [6]string
}

// prepareSeal seals the whitelisted credentials in data without writing
// anything. It returns the redacted JSON and the sealed column values a
// persist step must store together. A vault-less install returns data unchanged
// with the row's current sealed pair, so persisting it writes the columns back
// as they were read.
func (r *Repo) prepareSeal(id, data string) (preparedSeal, error) {
	out := preparedSeal{data: data}
	out.sealedPair = r.sealedPairFor(id)
	if !r.sealingEnabled() || data == "" {
		return out, nil
	}
	fields, ok := decodeObject(data)
	if !ok {
		return out, nil
	}
	sealedAny := false
	for _, slot := range SealedSlots {
		payload, taken := takeSlotFields(fields, slot)
		if !taken {
			continue
		}
		if slot == SlotSecret {
			if psd, ok := fields["providerSpecificData"].(map[string]any); ok {
				if payload == nil {
					payload = make(map[string]any)
				}
				for _, name := range providerSpecificSecretFields {
					if s, ok := psd[name].(string); ok && s != "" {
						payload["nested.providerSpecificData."+name] = s
						delete(psd, name)
					}
				}
			}
			r.mergeExistingSecretSlot(id, payload)
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return out, fmt.Errorf("prepare seal connection %s/%s: marshal: %w", id, slot, err)
		}
		wrapped, ciphertext, err := r.Vault().Seal(string(encoded))
		if err != nil {
			return out, fmt.Errorf("prepare seal connection %s/%s: %w", id, slot, err)
		}
		r.setSealedPairSlot(&out.sealedPair, slot, wrapped, ciphertext)
		for name := range payload {
			if len(name) > 28 && name[:28] == "nested.providerSpecificData." {
				continue
			}
			delete(fields, name)
		}
		sealedAny = true
	}
	if psd, ok := fields["providerSpecificData"].(map[string]any); ok {
		nestedPayload := make(map[string]any)
		for _, name := range providerSpecificSecretFields {
			if s, ok := psd[name].(string); ok && s != "" {
				nestedPayload["nested.providerSpecificData."+name] = s
				delete(psd, name)
			}
		}
		if len(nestedPayload) > 0 {
			r.mergeExistingSecretSlot(id, nestedPayload)
			encoded, err := json.Marshal(nestedPayload)
			if err != nil {
				return out, fmt.Errorf("prepare seal connection %s/nested: marshal: %w", id, err)
			}
			wrapped, ciphertext, err := r.Vault().Seal(string(encoded))
			if err != nil {
				return out, fmt.Errorf("prepare seal connection %s/nested: %w", id, err)
			}
			r.setSealedPairSlot(&out.sealedPair, SlotSecret, wrapped, ciphertext)
			sealedAny = true
		}
	}
	if !sealedAny {
		return out, nil
	}
	redacted, err := json.Marshal(fields)
	if err != nil {
		return out, fmt.Errorf("prepare seal connection %s: marshal redacted: %w", id, err)
	}
	out.data = string(redacted)
	return out, nil
}

// setSealedPairSlot writes one slot's sealed pair into the fixed-width array.
func (r *Repo) setSealedPairSlot(pair *[6]string, slot, wrapped, ciphertext string) {
	cols, known := slotColumns[slot]
	if !known {
		return
	}
	for i, name := range []string{"secretWrappedDEK", "secretCiphertext", "tokenWrappedDEK", "tokenCiphertext", "refreshWrappedDEK", "refreshCiphertext"} {
		switch name {
		case cols[0]:
			pair[i] = wrapped
		case cols[1]:
			pair[i] = ciphertext
		}
	}
}
