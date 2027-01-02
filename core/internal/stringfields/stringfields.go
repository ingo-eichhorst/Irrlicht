// Package stringfields finds the strings a value can hold, for tests that
// check which of them survive an operation: fill a value, run the operation,
// and compare what is left with a list (#2372). A field added to the type
// later is filled and reported like the others. One of a kind that could hold
// text where Left does not look makes Fill panic.
package stringfields

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Fill gives every exported field below the pointer v a value, and every
// string its own path, such as "Metrics.Tasks.Subject".
func Fill(v any) { fill(reflect.ValueOf(v).Elem(), "") }

func fill(v reflect.Value, path string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(path)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), path)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			panic(fmt.Sprintf("stringfields: %s is a %s, which can hold text", path, v.Type()))
		}
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), path)
	case reflect.Map:
		key, elem := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(key, path+".key")
		fill(elem, path)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, elem)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			f := v.Type().Field(i)
			switch {
			case f.Anonymous:
				fill(v.Field(i), path)
			case f.IsExported():
				fill(v.Field(i), strings.TrimPrefix(path+"."+f.Name, "."))
			}
		}
	case reflect.Interface, reflect.Array:
		panic(fmt.Sprintf("stringfields: %s is a %s, which can hold text", path, v.Type()))
	}
}

// Left lists the distinct strings v holds, sorted. On a value from Fill these
// are the paths of the fields that still have their string.
func Left(v any) []string {
	var out []string
	collect(reflect.ValueOf(v), &out)
	slices.Sort(out)
	return slices.Compact(out)
}

func collect(v reflect.Value, out *[]string) {
	switch v.Kind() {
	case reflect.String:
		if v.String() != "" {
			*out = append(*out, v.String())
		}
	case reflect.Pointer:
		if !v.IsNil() {
			collect(v.Elem(), out)
		}
	case reflect.Slice:
		for i := range v.Len() {
			collect(v.Index(i), out)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			collect(k, out)
			collect(v.MapIndex(k), out)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			collect(v.Field(i), out)
		}
	}
}
