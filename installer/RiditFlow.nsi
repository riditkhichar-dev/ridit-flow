; Ridit Flow - per-user Windows installer (NSIS 3, Modern UI 2)
; Build: installer/build-installer.sh   (or: makensis installer/RiditFlow.nsi)
;
; No API key is ever embedded here. The user types it on the "Groq API key"
; page; it is handed to RiditFlow.exe through a temp file (never a command
; line) and written to %APPDATA%\RiditFlow\config.json by the app itself.

Unicode true
ManifestDPIAware true
ManifestSupportedOS Win10
SetCompressor /SOLID lzma

!define APP_NAME      "Ridit Flow"
!define APP_EXE       "RiditFlow.exe"
!define APP_VERSION   "1.5.0"
!define APP_VERSION4  "1.5.0.0"
!define PUBLISHER     "Ridit Khichar"
!define UNINST_EXE    "Uninstall.exe"
!define UNINST_KEY    "Software\Microsoft\Windows\CurrentVersion\Uninstall\RiditFlow"
!define RUN_KEY       "Software\Microsoft\Windows\CurrentVersion\Run"
!define RUN_VALUE     "RiditFlow"
!define MAIN_WNDCLASS "RiditFlowMain"   ; ui.go registerClass
!define MSG_QUIT      0x8003            ; ui.go msgQuit = WM_APP + 3
!define SM_FOLDER     "$SMPROGRAMS\Ridit Flow"

!ifndef DIST
  !define DIST "../dist"
!endif
!ifndef OUTFILE
  !define OUTFILE "${DIST}/RiditFlow-Setup.exe"
!endif

Name "${APP_NAME}"
Caption "${APP_NAME} ${APP_VERSION} Setup"
UninstallCaption "Uninstall ${APP_NAME}"
OutFile "${OUTFILE}"
RequestExecutionLevel user
InstallDir "$LOCALAPPDATA\Programs\Ridit Flow"
InstallDirRegKey HKCU "${UNINST_KEY}" "InstallLocation"
BrandingText "${APP_NAME} ${APP_VERSION}"
ShowInstDetails hide
ShowUninstDetails hide

VIProductVersion "${APP_VERSION4}"
VIFileVersion    "${APP_VERSION4}"
VIAddVersionKey /LANG=1033 "ProductName"      "${APP_NAME}"
VIAddVersionKey /LANG=1033 "ProductVersion"   "${APP_VERSION}"
VIAddVersionKey /LANG=1033 "FileVersion"      "${APP_VERSION}"
VIAddVersionKey /LANG=1033 "FileDescription"  "${APP_NAME} Setup"
VIAddVersionKey /LANG=1033 "CompanyName"      "${PUBLISHER}"
VIAddVersionKey /LANG=1033 "LegalCopyright"   "Copyright (c) 2026 ${PUBLISHER}"
VIAddVersionKey /LANG=1033 "OriginalFilename" "RiditFlow-Setup.exe"
VIAddVersionKey /LANG=1033 "InternalName"     "RiditFlow-Setup"

!include "MUI2.nsh"
!include "nsDialogs.nsh"
!include "LogicLib.nsh"
!include "FileFunc.nsh"
!include "WinVer.nsh"
!include "x64.nsh"

; ---------------------------------------------------------------- look
!define MUI_ICON   "ridit-flow.ico"
!define MUI_UNICON "ridit-flow.ico"
!define MUI_WELCOMEFINISHPAGE_BITMAP   "wizard.bmp"
!define MUI_UNWELCOMEFINISHPAGE_BITMAP "wizard.bmp"
!define MUI_HEADERIMAGE
!define MUI_HEADERIMAGE_RIGHT
!define MUI_HEADERIMAGE_BITMAP   "header.bmp"
!define MUI_HEADERIMAGE_UNBITMAP "header.bmp"
!define MUI_ABORTWARNING
!define MUI_UNABORTWARNING

Var GroqKey        ; what the user typed (kept in memory only)
Var HasKey         ; 1 when config.json already holds a key
Var hKeyField
Var hDesktopCB
Var BoldFont

; ---------------------------------------------------------------- pages
!define MUI_WELCOMEPAGE_TITLE "Welcome to ${APP_NAME} ${APP_VERSION}"
!define MUI_WELCOMEPAGE_TEXT "Ridit Flow lets you speak anywhere you can type: your browser, ChatGPT, WhatsApp Desktop, VS Code, Word and more.$\r$\n$\r$\nHold Ctrl + Win (or click your mouse Back button), talk, and the text appears where your cursor is.$\r$\n$\r$\nThis installs Ridit Flow for your Windows account only. No administrator rights are needed.$\r$\n$\r$\nClick Next to continue."
!insertmacro MUI_PAGE_WELCOME

!insertmacro MUI_PAGE_LICENSE "LICENSE.txt"

Page custom KeyPageCreate KeyPageLeave

!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES

!define MUI_FINISHPAGE_TITLE "Ridit Flow is ready"
!define MUI_FINISHPAGE_TEXT "Look for the purple microphone in the system tray (it may be under the ^ arrow).$\r$\n$\r$\nHold Ctrl + Win, or click your mouse Back button, and speak."
!define MUI_FINISHPAGE_RUN
!define MUI_FINISHPAGE_RUN_TEXT "Launch Ridit Flow"
!define MUI_FINISHPAGE_RUN_FUNCTION LaunchApp
!define MUI_FINISHPAGE_SHOWREADME
!define MUI_FINISHPAGE_SHOWREADME_TEXT "Start with Windows"
!define MUI_FINISHPAGE_SHOWREADME_FUNCTION NoOp   ; handled in FinishLeave
!define MUI_PAGE_CUSTOMFUNCTION_SHOW FinishShow
!define MUI_PAGE_CUSTOMFUNCTION_LEAVE FinishLeave  ; runs before MUI's RUN handling
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"

; ---------------------------------------------------------------- helpers

; Ask a running Ridit Flow to quit (removes its tray icon cleanly), then
; force-close anything left so RiditFlow.exe can be replaced/deleted.
!macro CLOSE_APP UN
Function ${UN}CloseApp
  Push $0
  Push $1
  FindWindow $0 "${MAIN_WNDCLASS}" ""
  ${If} $0 <> 0
    DetailPrint "Closing Ridit Flow..."
    SendMessage $0 ${MSG_QUIT} 0 0 /TIMEOUT=3000
    StrCpy $1 0
    ${DoUntil} $0 = 0
      Sleep 100
      FindWindow $0 "${MAIN_WNDCLASS}" ""
      IntOp $1 $1 + 1
      ${If} $1 >= 50   ; give it 5 seconds at most
        ${ExitDo}
      ${EndIf}
    ${Loop}
    Sleep 500
  ${EndIf}
  nsExec::Exec '"$SYSDIR\taskkill.exe" /IM ${APP_EXE} /F'
  Pop $1
  ${If} $1 = 0
    Sleep 700   ; let Windows release the file
  ${EndIf}
  Pop $1
  Pop $0
FunctionEnd
!macroend
!insertmacro CLOSE_APP ""
!insertmacro CLOSE_APP "un."

; Trim spaces, tabs and line breaks from both ends of the string on the stack.
Function TrimStr
  Exch $0
  Push $1
  ${Do}
    StrCpy $1 $0 1
    ${If} $1 == " "
    ${OrIf} $1 == "$\t"
    ${OrIf} $1 == "$\r"
    ${OrIf} $1 == "$\n"
      StrCpy $0 $0 "" 1
    ${Else}
      ${ExitDo}
    ${EndIf}
  ${Loop}
  ${Do}
    StrCpy $1 $0 1 -1
    ${If} $1 == " "
    ${OrIf} $1 == "$\t"
    ${OrIf} $1 == "$\r"
    ${OrIf} $1 == "$\n"
      StrCpy $0 $0 -1
    ${Else}
      ${ExitDo}
    ${EndIf}
  ${Loop}
  Pop $1
  Exch $0
FunctionEnd

; Sets $HasKey=1 when %APPDATA%\RiditFlow\config.json has a non-empty
; "groq_api_key" value. Reads the file only; the key itself is not kept.
Function DetectExistingKey
  StrCpy $HasKey 0
  Push $0
  Push $1
  Push $2
  Push $3
  Push $4
  ClearErrors
  FileOpen $0 "$APPDATA\RiditFlow\config.json" r
  ${IfNot} ${Errors}
    ${Do}
      ClearErrors
      FileRead $0 $1
      ${If} ${Errors}
        ${ExitDo}
      ${EndIf}
      StrLen $4 $1
      StrCpy $2 0
      ${DoWhile} $2 < $4
        StrCpy $3 $1 14 $2
        ${If} $3 S== '"groq_api_key"'
          IntOp $2 $2 + 14
          ${Do}   ; skip  :  and whitespace
            StrCpy $3 $1 1 $2
            ${If} $3 == " "
            ${OrIf} $3 == ":"
            ${OrIf} $3 == "$\t"
              IntOp $2 $2 + 1
            ${Else}
              ${ExitDo}
            ${EndIf}
          ${Loop}
          StrCpy $3 $1 1 $2
          IntOp $2 $2 + 1
          ${If} $3 == '"'
            StrCpy $3 $1 1 $2
            ${If} $3 != '"'
            ${AndIf} $3 != ""
              StrCpy $HasKey 1
            ${EndIf}
          ${EndIf}
          ${ExitDo}
        ${EndIf}
        IntOp $2 $2 + 1
      ${Loop}
      StrCpy $1 ""
    ${LoopUntil} $HasKey = 1
    FileClose $0
  ${EndIf}
  Pop $4
  Pop $3
  Pop $2
  Pop $1
  Pop $0
FunctionEnd

Function .onInit
  SetShellVarContext current
  ${IfNot} ${AtLeastWin10}
    MessageBox MB_OK|MB_ICONSTOP "Ridit Flow needs Windows 10 or Windows 11." /SD IDOK
    Abort
  ${EndIf}
  ${If} ${IsNativeIA32}
    MessageBox MB_OK|MB_ICONSTOP "Ridit Flow needs 64-bit Windows." /SD IDOK
    Abort
  ${EndIf}
  System::Call 'kernel32::CreateMutexW(p 0, i 0, w "RiditFlowSetupMutex") p .r1 ?e'
  Pop $0
  ${If} $0 = 183   ; ERROR_ALREADY_EXISTS
    MessageBox MB_OK|MB_ICONINFORMATION "Ridit Flow Setup is already running." /SD IDOK
    Abort
  ${EndIf}
  StrCpy $GroqKey ""
  Call DetectExistingKey
FunctionEnd

Function NoOp
FunctionEnd

; ---------------------------------------------------------------- key page

Function OnKeyLink
  Pop $0
  ExecShell "open" "https://console.groq.com/keys"
FunctionEnd

Function KeyPageCreate
  !insertmacro MUI_HEADER_TEXT "Groq API key" "Ridit Flow uses your own free Groq key to turn speech into text."
  nsDialogs::Create 1018
  Pop $0
  ${If} $0 == error
    Abort
  ${EndIf}

  ${NSD_CreateLabel} 0 0 100% 18u "Paste your Groq API key below. If you don't have one yet, create a free key here (it starts with gsk_):"
  Pop $0

  ${NSD_CreateLink} 0 20u 100% 10u "https://console.groq.com/keys"
  Pop $0
  ${NSD_OnClick} $0 OnKeyLink

  ${NSD_CreateLabel} 0 38u 100% 10u "Groq API key:"
  Pop $0

  ${NSD_CreatePassword} 0 50u 100% 13u ""
  Pop $hKeyField
  SendMessage $hKeyField ${EM_SETLIMITTEXT} 512 0
  ${If} $GroqKey != ""
    ${NSD_SetText} $hKeyField $GroqKey   ; user came back with Back
  ${EndIf}

  ${If} $HasKey = 1
    ${NSD_CreateLabel} 0 69u 100% 20u "A Groq API key is already set on this PC. Leave the box empty to keep it, or paste a new key to replace it."
    Pop $0
    CreateFont $BoldFont "$(^Font)" "$(^FontSize)" "700"
    SendMessage $0 ${WM_SETFONT} $BoldFont 1
    SetCtlColors $0 0x107C10 transparent
  ${Else}
    ${NSD_CreateLabel} 0 69u 100% 20u "You can also leave it empty for now. Ridit Flow will ask for the key the first time it starts."
    Pop $0
  ${EndIf}

  ${NSD_CreateLabel} 0 98u 100% 30u "Your key stays only on this PC, in %APPDATA%\RiditFlow\config.json. It is sent only to Groq (api.groq.com) and is never shared with anyone else."
  Pop $0
  SetCtlColors $0 0x5A5A5A transparent

  ${NSD_SetFocus} $hKeyField
  nsDialogs::Show
FunctionEnd

Function KeyPageLeave
  ${NSD_GetText} $hKeyField $GroqKey
  Push $GroqKey
  Call TrimStr
  Pop $GroqKey
  ${If} $GroqKey == ""
    Return
  ${EndIf}
  ; A key never contains spaces.
  Push $0
  Push $1
  Push $2
  StrLen $1 $GroqKey
  StrCpy $2 0
  ${DoWhile} $2 < $1
    StrCpy $0 $GroqKey 1 $2
    ${If} $0 == " "
      Pop $2
      Pop $1
      Pop $0
      MessageBox MB_OK|MB_ICONEXCLAMATION "The key can't contain spaces. Please paste it again."
      Abort
    ${EndIf}
    IntOp $2 $2 + 1
  ${Loop}
  Pop $2
  Pop $1
  Pop $0
  StrCpy $0 $GroqKey 4
  ${If} $0 S!= "gsk_"
    MessageBox MB_YESNO|MB_ICONQUESTION "That doesn't look like a Groq API key (they start with gsk_).$\r$\n$\r$\nUse it anyway?" IDYES +2
    Abort
  ${EndIf}
FunctionEnd

; ---------------------------------------------------------------- install

Section "Ridit Flow" SecMain
  SectionIn RO
  SetShellVarContext current
  Call CloseApp

  SetOutPath "$INSTDIR"
  SetOverwrite on
  File "${DIST}/${APP_EXE}"
  File "${DIST}/WebView2Loader.dll"
  File "/oname=README.txt" "../README.txt"
  File "LICENSE.txt"
  WriteUninstaller "$INSTDIR\${UNINST_EXE}"

  ; Start menu
  CreateDirectory "${SM_FOLDER}"
  CreateShortCut "${SM_FOLDER}\Ridit Flow.lnk" "$INSTDIR\${APP_EXE}" "" "$INSTDIR\${APP_EXE}" 0 SW_SHOWNORMAL "" "Push-to-talk dictation"
  CreateShortCut "${SM_FOLDER}\Uninstall Ridit Flow.lnk" "$INSTDIR\${UNINST_EXE}" "" "$INSTDIR\${UNINST_EXE}" 0

  ; Settings > Apps / Programs and Features
  WriteRegStr   HKCU "${UNINST_KEY}" "DisplayName"          "${APP_NAME}"
  WriteRegStr   HKCU "${UNINST_KEY}" "DisplayVersion"       "${APP_VERSION}"
  WriteRegStr   HKCU "${UNINST_KEY}" "Publisher"            "${PUBLISHER}"
  WriteRegStr   HKCU "${UNINST_KEY}" "DisplayIcon"          "$INSTDIR\${APP_EXE},0"
  WriteRegStr   HKCU "${UNINST_KEY}" "InstallLocation"      "$INSTDIR"
  WriteRegStr   HKCU "${UNINST_KEY}" "UninstallString"      '"$INSTDIR\${UNINST_EXE}"'
  WriteRegStr   HKCU "${UNINST_KEY}" "QuietUninstallString" '"$INSTDIR\${UNINST_EXE}" /S'
  WriteRegDWORD HKCU "${UNINST_KEY}" "NoModify"     1
  WriteRegDWORD HKCU "${UNINST_KEY}" "NoRepair"     1
  WriteRegDWORD HKCU "${UNINST_KEY}" "VersionMajor" 1
  WriteRegDWORD HKCU "${UNINST_KEY}" "VersionMinor" 5
  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2   ; KB
  WriteRegDWORD HKCU "${UNINST_KEY}" "EstimatedSize" $0

  ; Groq key -> config.json, via a temp file the app reads and deletes.
  ${If} $GroqKey != ""
    DetailPrint "Saving your Groq API key..."
    InitPluginsDir
    ClearErrors
    FileOpen $0 "$PLUGINSDIR\rf-key.tmp" w
    ${IfNot} ${Errors}
      FileWriteUTF16LE /BOM $0 $GroqKey
      FileClose $0
      nsExec::Exec '"$INSTDIR\${APP_EXE}" --setup --key-file "$PLUGINSDIR\rf-key.tmp"'
      Pop $1
    ${Else}
      StrCpy $1 "file"
    ${EndIf}
    Delete "$PLUGINSDIR\rf-key.tmp"
    StrCpy $GroqKey ""
    ${If} $1 != 0
      MessageBox MB_OK|MB_ICONEXCLAMATION "Ridit Flow couldn't save your API key (code $1).$\r$\nIt will ask for the key the first time it starts." /SD IDOK
    ${EndIf}
  ${EndIf}

  ; Silent installs never reach the Finish page: use the defaults there.
  ${If} ${Silent}
    WriteRegStr HKCU "${RUN_KEY}" "${RUN_VALUE}" '"$INSTDIR\${APP_EXE}"'
  ${EndIf}
SectionEnd

; ---------------------------------------------------------------- finish page

Function FinishShow
  ${NSD_CreateCheckbox} 120u 130u 195u 10u "Create a desktop shortcut"
  Pop $hDesktopCB
  SetCtlColors $hDesktopCB "" "${MUI_BGCOLOR}"
  ${If} ${FileExists} "$DESKTOP\Ridit Flow.lnk"
    ${NSD_Check} $hDesktopCB
  ${EndIf}
FunctionEnd

Function FinishLeave
  ; "Start with Windows" (the MUI SHOWREADME checkbox). Same value format as
  ; config.go setAutostart: the quoted exe path.
  ${NSD_GetState} $mui.FinishPage.ShowReadme $0
  ${If} $0 = ${BST_CHECKED}
    WriteRegStr HKCU "${RUN_KEY}" "${RUN_VALUE}" '"$INSTDIR\${APP_EXE}"'
    nsExec::Exec '"$INSTDIR\${APP_EXE}" --setup --autostart on'
    Pop $1
  ${Else}
    DeleteRegValue HKCU "${RUN_KEY}" "${RUN_VALUE}"
    nsExec::Exec '"$INSTDIR\${APP_EXE}" --setup --autostart off'
    Pop $1
  ${EndIf}

  ${NSD_GetState} $hDesktopCB $0
  ${If} $0 = ${BST_CHECKED}
    CreateShortCut "$DESKTOP\Ridit Flow.lnk" "$INSTDIR\${APP_EXE}" "" "$INSTDIR\${APP_EXE}" 0
  ${Else}
    Delete "$DESKTOP\Ridit Flow.lnk"
  ${EndIf}
  ; MUI then runs LaunchApp if "Launch Ridit Flow" is ticked.
FunctionEnd

Function LaunchApp
  Exec '"$INSTDIR\${APP_EXE}"'
FunctionEnd

; ---------------------------------------------------------------- uninstall

Function un.onInit
  SetShellVarContext current
FunctionEnd

Section "Uninstall"
  SetShellVarContext current
  Call un.CloseApp

  Delete "$INSTDIR\${APP_EXE}"
  Delete "$INSTDIR\WebView2Loader.dll"
  Delete "$INSTDIR\README.txt"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\${UNINST_EXE}"
  RMDir "$INSTDIR"   ; only if empty: never removes anything we didn't put there

  Delete "${SM_FOLDER}\Ridit Flow.lnk"
  Delete "${SM_FOLDER}\Uninstall Ridit Flow.lnk"
  RMDir "${SM_FOLDER}"
  Delete "$DESKTOP\Ridit Flow.lnk"

  DeleteRegValue HKCU "${RUN_KEY}" "${RUN_VALUE}"
  DeleteRegKey HKCU "${UNINST_KEY}"

  ${If} $APPDATA != ""
  ${AndIf} ${FileExists} "$APPDATA\RiditFlow\*.*"
    MessageBox MB_YESNO|MB_ICONQUESTION|MB_DEFBUTTON2 "Also delete your settings, API key, dictation history and meeting notes?$\r$\n$\r$\n($APPDATA\RiditFlow)" /SD IDNO IDNO keep_settings
      RMDir /r "$APPDATA\RiditFlow"
    keep_settings:
  ${EndIf}
SectionEnd
