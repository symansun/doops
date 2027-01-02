package agentserver

// Tool handlers for the session workspace: file reads and writes, chunked
// upload and pull, COS transfer and workspace cleanup.

import ()

func (gw *Gateway) handleToolFileRead(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleFileRead(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolFileWrite(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleFileWrite(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolWorkspaceRead(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := handleWorkspaceRead(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolWorkspaceBegin(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleWorkspaceBegin(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolWorkspaceChunk(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleWorkspaceChunk(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolWorkspaceCommit(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleWorkspaceCommit(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolWorkspacePullBegin(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleWorkspacePullBegin(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolWorkspacePullChunk(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleWorkspacePullChunk(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolCosSync(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleCOSSync(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolCleanWorkspace(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleCleanWorkspace(argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}
