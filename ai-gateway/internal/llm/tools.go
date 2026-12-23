package llm

// LocalTools 是服务端登记的客户端本地工具。客户端只能按名称启用，不能自带 schema，
// 避免任意工具描述被注入提示词。实际执行与授权都发生在客户端。
var LocalTools = map[string]ToolDef{
	"list_local_dir": {
		Name: "list_local_dir", Description: "列出用户授权工作区内某个目录的文件和子目录。",
		Parameters: params(obj{"path": strParam("相对工作区根目录的路径，根目录用 \".\"")}, "path"),
	},
	"read_local_file": {
		Name: "read_local_file", Description: "读取用户授权工作区内的一个 UTF-8 文本文件。",
		Parameters: params(obj{"path": strParam("相对工作区根目录的文件路径")}, "path"),
	},
	"write_local_file": {
		Name: "write_local_file", Description: "写入（创建或整体覆盖）用户授权工作区内的一个文本文件，执行前用户会逐次确认。",
		Parameters: params(obj{"path": strParam("相对工作区根目录的文件路径"), "content": strParam("完整的文件内容")}, "path", "content"),
	},
}

func strParam(desc string) obj { return obj{"type": "string", "description": desc} }

func params(props obj, required ...string) obj {
	return obj{"type": "object", "properties": props, "required": required}
}
