package plugin

import (
	"sort"

	"unionstudio/platform/host"
)

// testHost 造一个只接了内置方法的宿主，给 runner 的测试用。
// fields 只关心 key 与"是不是凭据"，其余语义平台不解释；
// 只给了 values 时按 values 的键补齐声明，模拟"清单里声明过这些参数"。
func testHost(values map[string]string, fields []Field) HostHandler {
	d := host.New()
	d.RegisterCore(host.Core{})
	if values == nil {
		values = map[string]string{}
	}
	hf := make([]host.Field, 0, len(fields)+len(values))
	declared := map[string]bool{}
	for _, f := range fields {
		hf = append(hf, host.Field{Key: f.Key, Credential: f.Credential()})
		declared[f.Key] = true
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		if !declared[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		hf = append(hf, host.Field{Key: k, Credential: CredentialKey(k)})
	}
	return hostFunc(func(f HostFrame) HostReply {
		reply := d.Handle(host.Call{
			Method:  f.Host,
			FrameID: f.ID,
			Params:  f.Params,
			Fields:  hf,
			Values:  values,
			Mask:    MaskSecret,
		})
		return toHostReply(f.ID, reply)
	})
}
