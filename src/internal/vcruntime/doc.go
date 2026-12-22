// Package vcruntime copies the Microsoft Visual C++ runtime DLLs next to the
// Windows llama.cpp programs of a pack.
//
// The official llama.cpp Windows builds need vcruntime140.dll, vcruntime140_1.dll
// and msvcp140.dll, and the release zips do not include them, so a freshly
// installed Windows without the "Visual C++ Redistributable" cannot start the
// server. Windows looks for DLLs in the program's own folder first, so copying
// these files next to llama-server.exe ("app-local deployment") fixes this
// without installing anything. The x64 builds need the three files; in the
// arm64 build measured (llama.cpp b13046 win-cpu-arm64) only vcruntime140.dll
// and msvcp140.dll were needed. Files of another processor type are never copied.
package vcruntime
