// 由 UnionStudioDesigner 生成，每次构建都会重写：不要手改，也不要另写 main。
// 入口只做一件事：把插件挂到运行时上，握手、心跳、生命周期调度都在 SDK 里。
package main

import "unionstudio/platform/plugin/sdk"

func main() {
	sdk.RunService(&impl{})
}
