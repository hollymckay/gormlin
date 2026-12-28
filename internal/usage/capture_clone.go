package usage

import (
	"reflect"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func cloneAttemptState(st attemptState) attemptState {
	st.view = cloneUsageData(st.view)
	st.baseline = cloneUsageData(st.baseline)
	st.cumulative = cloneUsageData(st.cumulative)
	return st
}

// Usage projections are acyclic data: pointers, slices, maps and value structs.
// Copy every exported field recursively so nested evidence, policy overrides,
// raw numeric facts and future optional fields cannot alias a later write.
// Private value internals (notably time.Time) are immutable and stay intact.
// Unlike a JSON round trip this preserves exact numbers, nils and timestamps.
func cloneUsageData[T any](source T) T {
	return cloneUsageValue(reflect.ValueOf(source)).Interface().(T)
}

// detachedViews deep-copies the views of frozen book states for a read whose
// result leaves the store's ownership (AttemptsInWindow). Reads that stay
// inside one summary use views instead. States arrive as pointers to frozen
// book entries or to this read's own detached clones; either way each view is
// cloned again, so nested evidence, overrides and numeric facts never alias
// the store or a sibling row.
func detachedViews(states []*attemptState) []seam.UsageAttemptView {
	out := make([]seam.UsageAttemptView, len(states))
	for i := range states {
		out[i] = cloneUsageData(states[i].view)
	}
	return out
}

func cloneUsageValue(source reflect.Value) reflect.Value {
	switch source.Kind() {
	case reflect.Interface:
		if source.IsNil() {
			return reflect.Zero(source.Type())
		}
		out := reflect.New(source.Type()).Elem()
		out.Set(cloneUsageValue(source.Elem()))
		return out
	case reflect.Pointer:
		if source.IsNil() {
			return reflect.Zero(source.Type())
		}
		out := reflect.New(source.Type().Elem())
		out.Elem().Set(cloneUsageValue(source.Elem()))
		return out
	case reflect.Slice:
		if source.IsNil() {
			return reflect.Zero(source.Type())
		}
		out := reflect.MakeSlice(source.Type(), source.Len(), source.Len())
		for i := 0; i < source.Len(); i++ {
			out.Index(i).Set(cloneUsageValue(source.Index(i)))
		}
		return out
	case reflect.Map:
		if source.IsNil() {
			return reflect.Zero(source.Type())
		}
		out := reflect.MakeMapWithSize(source.Type(), source.Len())
		for _, key := range source.MapKeys() {
			out.SetMapIndex(key, cloneUsageValue(source.MapIndex(key)))
		}
		return out
	case reflect.Struct:
		out := reflect.New(source.Type()).Elem()
		out.Set(source)
		for i := 0; i < source.NumField(); i++ {
			if source.Type().Field(i).IsExported() {
				out.Field(i).Set(cloneUsageValue(source.Field(i)))
			}
		}
		return out
	case reflect.Array:
		out := reflect.New(source.Type()).Elem()
		for i := 0; i < source.Len(); i++ {
			out.Index(i).Set(cloneUsageValue(source.Index(i)))
		}
		return out
	default:
		return source
	}
}
