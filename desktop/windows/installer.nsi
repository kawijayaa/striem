; Installs Striem for the current user, which needs no administrator.
; Built by desktop/Dockerfile: makensis -DVERSION=... -DOUT=... installer.nsi
Unicode true
!include MUI2.nsh
!include LogicLib.nsh
!include FileFunc.nsh

!define UNINSTALL "Software\Microsoft\Windows\CurrentVersion\Uninstall\Striem"
!define CAPABILITIES "Software\Striem\Capabilities"
!define WEBVIEW "Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"

Name "Striem"
OutFile "${OUT}"
RequestExecutionLevel user
InstallDir "$LOCALAPPDATA\Programs\Striem"
InstallDirRegKey HKCU "${UNINSTALL}" "InstallLocation"
SetCompressor /SOLID lzma
ManifestDPIAware true
VIProductVersion "${NUMBERS}"
VIAddVersionKey "ProductName" "Striem"
VIAddVersionKey "FileDescription" "Striem installer"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "Copyright (c) 2026 Muhammad Oka. MIT License."

!define MUI_ICON "striem.ico"
!define MUI_UNICON "striem.ico"
!define MUI_FINISHPAGE_RUN "$INSTDIR\striem-desktop.exe"
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

; Offers Striem under "Open with" for a file type, without taking it over.
!macro Offer EXT
  WriteRegStr HKCU "Software\Classes\${EXT}\OpenWithProgids" "Striem.Log" ""
  WriteRegStr HKCU "${CAPABILITIES}\FileAssociations" "${EXT}" "Striem.Log"
!macroend
!macro Withdraw EXT
  DeleteRegValue HKCU "Software\Classes\${EXT}\OpenWithProgids" "Striem.Log"
!macroend
!macro EachType DO
  !insertmacro ${DO} ".evtx"
  !insertmacro ${DO} ".json"
  !insertmacro ${DO} ".jsonl"
  !insertmacro ${DO} ".ndjson"
  !insertmacro ${DO} ".csv"
  !insertmacro ${DO} ".tsv"
  !insertmacro ${DO} ".log"
  !insertmacro ${DO} ".gz"
!macroend

; An open Striem holds its program file.
!macro WaitForExit UN
Function ${UN}WaitForExit
  ${Do}
    ${IfNot} ${FileExists} "$INSTDIR\striem-desktop.exe"
      ${ExitDo}
    ${EndIf}
    ClearErrors
    FileOpen $0 "$INSTDIR\striem-desktop.exe" a
    ${IfNot} ${Errors}
      FileClose $0
      ${ExitDo}
    ${EndIf}
    MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "Striem is open. Close it, then try again." /SD IDCANCEL IDRETRY +2
    Abort
  ${Loop}
FunctionEnd
!macroend
!insertmacro WaitForExit ""
!insertmacro WaitForExit "un."

Section
  Call WaitForExit
  SetOutPath "$INSTDIR"
  File "striem-desktop.exe"
  File "LICENSE.txt"
  File "THIRD-PARTY.txt"
  WriteUninstaller "$INSTDIR\uninstall.exe"
  CreateShortcut "$SMPROGRAMS\Striem.lnk" "$INSTDIR\striem-desktop.exe"

  WriteRegStr HKCU "Software\Classes\Striem.Log" "" "Log file"
  WriteRegStr HKCU "Software\Classes\Striem.Log\DefaultIcon" "" "$INSTDIR\striem-desktop.exe,0"
  WriteRegStr HKCU "Software\Classes\Striem.Log\shell\open\command" "" '"$INSTDIR\striem-desktop.exe" "%1"'
  WriteRegStr HKCU "${CAPABILITIES}" "ApplicationName" "Striem"
  WriteRegStr HKCU "${CAPABILITIES}" "ApplicationDescription" "Query log files with KQL"
  WriteRegStr HKCU "Software\RegisteredApplications" "Striem" "${CAPABILITIES}"
  !insertmacro EachType Offer

  WriteRegStr HKCU "${UNINSTALL}" "DisplayName" "Striem"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayIcon" "$INSTDIR\striem-desktop.exe"
  WriteRegStr HKCU "${UNINSTALL}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKCU "${UNINSTALL}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINSTALL}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL}" "NoRepair" 1
  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  WriteRegDWORD HKCU "${UNINSTALL}" "EstimatedSize" $0
  ${RefreshShellIcons}

  ; Windows 11 and updated Windows 10 have WebView2, which shows the window.
  ReadRegStr $0 HKLM "SOFTWARE\WOW6432Node\${WEBVIEW}" "pv"
  ${If} $0 == ""
    ReadRegStr $0 HKCU "Software\${WEBVIEW}" "pv"
  ${EndIf}
  ${If} $0 == ""
  ${OrIf} $0 == "0.0.0.0"
    MessageBox MB_OK|MB_ICONINFORMATION "Striem needs the Microsoft Edge WebView2 Runtime, which this computer lacks. Get the Evergreen version from https://developer.microsoft.com/microsoft-edge/webview2/ before you start Striem." /SD IDOK
  ${EndIf}
SectionEnd

; Workspaces, saved queries and imported copies stay, as the log files do.
Section "un.Striem"
  Call un.WaitForExit
  Delete "$INSTDIR\striem-desktop.exe"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\THIRD-PARTY.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\Striem.lnk"
  !insertmacro EachType Withdraw
  DeleteRegKey HKCU "Software\Classes\Striem.Log"
  DeleteRegKey HKCU "Software\Striem"
  DeleteRegValue HKCU "Software\RegisteredApplications" "Striem"
  DeleteRegKey HKCU "${UNINSTALL}"
  ${RefreshShellIcons}
SectionEnd
