#ifndef MyAppVersion
  #define MyAppVersion "1.2.8"
#endif

[Setup]
AppId={{8E92D6B4-5A7C-4D31-9B18-4F2C0D91A6E1}
AppName=WhiteDesk
AppVersion={#MyAppVersion}
AppVerName=WhiteDesk {#MyAppVersion}
AppPublisher=WhiteDesk
DefaultDirName={autopf}\WhiteDesk
DefaultGroupName=WhiteDesk
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog
ArchitecturesInstallIn64BitMode=x64
AppMutex=Local\WhiteDeskUISingleton
CloseApplications=yes
OutputDir=..\dist
OutputBaseFilename=WhiteDesk-Windows-x64-Setup
SetupIconFile=..\assets\app.ico
UninstallDisplayIcon={app}\WhiteDesk.exe
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"

[Files]
Source: "..\dist\WhiteDesk.exe"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{group}\WhiteDesk"; Filename: "{app}\WhiteDesk.exe"
Name: "{autodesktop}\WhiteDesk"; Filename: "{app}\WhiteDesk.exe"; Tasks: desktopicon

[Run]
Filename: "{app}\WhiteDesk.exe"; Description: "{cm:LaunchProgram,WhiteDesk}"; Flags: nowait postinstall skipifsilent
