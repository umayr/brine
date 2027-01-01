package config

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Every field of the configuration that names an image is in ImageRefs: each is
// filled here, found by walking the types, and must be listed.
func TestImageRefsKnowsEveryImageField(t *testing.T) {
	t.Parallel()
	var cfg DillConfig
	var filled []string
	seen := map[reflect.Type]bool{}
	var fill func(v reflect.Value, path string)
	fill = func(v reflect.Value, path string) {
		switch v.Kind() {
		case reflect.Pointer:
			if v.Type().Elem().Kind() == reflect.Struct && !seen[v.Type().Elem()] {
				v.Set(reflect.New(v.Type().Elem()))
				fill(v.Elem(), path)
			}
		case reflect.Struct:
			seen[v.Type()] = true
			defer delete(seen, v.Type())
			for i := range v.NumField() {
				f := v.Type().Field(i)
				if !f.IsExported() {
					continue
				}
				if f.Type.Kind() == reflect.String && strings.Contains(f.Name, "Image") {
					v.Field(i).SetString(path + "." + f.Name)
					filled = append(filled, path+"."+f.Name)
					continue
				}
				fill(v.Field(i), path+"."+f.Name)
			}
		case reflect.Map:
			if v.Type().Elem().Kind() == reflect.Pointer {
				elem := reflect.New(v.Type().Elem()).Elem()
				fill(elem, path)
				if !elem.IsNil() {
					v.Set(reflect.MakeMap(v.Type()))
					v.SetMapIndex(reflect.ValueOf("x").Convert(v.Type().Key()), elem)
				}
			}
		}
	}
	fill(reflect.ValueOf(&cfg).Elem(), "config")
	var listed []string
	for _, ref := range cfg.ImageRefs() {
		listed = append(listed, ref.Reference)
	}
	for _, field := range filled {
		if !slices.Contains(listed, field) {
			t.Errorf("ImageRefs leaves out %s", field)
		}
	}

	// And the schema has no image that no field above holds.
	schema, err := os.ReadFile("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	// The image of Container, which ContainerSnapshot is, and Workload, which
	// Service and Job are. Job says its image again, to make it optional.
	images := strings.Count(string(schema), ": ImageReference")
	containers, workloads := strings.Count(string(schema), "extends Container {"), strings.Count(string(schema), "extends Workload {")
	if images != 2 || containers != 2 || workloads != 2 {
		t.Errorf("the schema names %d images in %d containers and %d workloads: add the new one to ImageRefs and here", images, containers, workloads)
	}
}
