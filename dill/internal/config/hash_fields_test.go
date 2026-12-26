package config

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// notHashed are the fields of a service that its hash leaves out, with why.
var notHashed = map[string]string{
	"DeclaredVolumes":  "the mounts that use a volume are hashed with its name",
	"DeclaredNetworks": "the networks the service joins are hashed with their settings",
	"DownHookDigest":   "it has a label of its own",
	"BaseDir":          "the bind mounts resolved against it are hashed",
	"PinnedImage":      "an operation sets it, not the recipe",
	"Hooks":            "hooks are jobs beside the container",
	"Snapshot":         "it is not part of the container",
	"Secrets":          "a service with unresolved secrets has no hash",
	"PullPolicy":       "it says when an image is pulled, not what runs",
	"DependsOn":        "it is the order of starts; conditions and policies are hashed",
	"NamespaceID":      "it is read from the engine",
	"CarriedVolumes":   "they are read from the engine",
	"CarriedHeld":      "it is read from the engine",
	"Holds":            "it is what a start waits for, not what the container is",
}

// Every field of a service is in its hash, or in notHashed with the reason. A
// forgotten one means that a changed recipe can plan as no change.
func TestHashKnowsEveryServiceField(t *testing.T) {
	raw := func(object string) []json.RawMessage { return []json.RawMessage{json.RawMessage(object)} }
	// Fields that take only some values.
	values := map[string]any{
		"Mounts":   raw(`{"type":"bind","source":"/data","target":"/data"}`),
		"Ports":    raw(`{"target":80,"protocol":"tcp"}`),
		"Networks": []NetworkAttachment{{Network: DefaultNetwork}},
	}
	payload := func(svc *Service) []byte {
		t.Helper()
		b, err := serviceHashPayload("app", "web", svc)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	empty := payload(&Service{})
	known := map[string]bool{}
	for f := range reflect.TypeFor[Service]().Fields() {
		known[f.Name] = true
		var svc Service
		field := reflect.ValueOf(&svc).Elem().FieldByIndex(f.Index)
		if value, ok := values[f.Name]; ok {
			field.Set(reflect.ValueOf(value))
		} else {
			fillValue(t, field)
		}
		changed := !bytes.Equal(payload(&svc), empty)
		switch reason := notHashed[f.Name]; {
		case !changed && reason == "":
			t.Errorf("the hash does not know Service.%s: add it to serviceHashPayload with omitempty, or to notHashed with the reason", f.Name)
		case changed && reason != "":
			t.Errorf("Service.%s is in the hash and in notHashed", f.Name)
		}
	}
	for name := range notHashed {
		if !known[name] {
			t.Errorf("notHashed names Service.%s, which is gone", name)
		}
	}
}

// fillValue sets v, and all in it, to something other than its zero value.
func fillValue(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString("1")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int:
		v.SetInt(2)
	case reflect.Int64:
		v.SetInt(8 << 20) // the least memory is 6 MiB
	case reflect.Uint8, reflect.Uint32, reflect.Uint64:
		v.SetUint('1')
	case reflect.Float64:
		v.SetFloat(1)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillValue(t, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillValue(t, v.Index(0))
	case reflect.Map:
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillValue(t, key)
		fillValue(t, value)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, value)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fillValue(t, v.Field(i))
			}
		}
	default:
		t.Fatalf("give a %s a value here", v.Type())
	}
}
