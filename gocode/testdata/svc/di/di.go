// Package di 模拟 dig 与 ai-chat 的 RegInfo 注册方式（夹具不引外部依赖）。
package di

type Controller interface{ GetMapping() []string }

type GroupOpt struct{ name string }

func Group(name string) GroupOpt { return GroupOpt{name} }

func Provide(ctor any, opts ...GroupOpt) {}

func RegInfo(method, path string, h func()) string { return path }
