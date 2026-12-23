Set fso = CreateObject("Scripting.FileSystemObject")
Set sh  = CreateObject("WScript.Shell")

scriptDir = fso.GetParentFolderName(WScript.ScriptFullName)
rootDir   = fso.GetParentFolderName(scriptDir)
exePath   = fso.BuildPath(rootDir, "bin\gemini-hands.exe")

If Not fso.FileExists(exePath) Then
    MsgBox "gemini-hands.exe not found at: " & exePath, vbExclamation, "Gemini Hands"
    WScript.Quit 1
End If

sh.CurrentDirectory = rootDir
sh.Run """" & exePath & """", 0, False
