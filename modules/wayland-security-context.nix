{config, lib, ...}:

with lib;
{
  options.waylandSecurityContext = {
    enable = mkEnableOption "Enable wayland security-context-v1 protocol";
    sandboxEngine = mkOption {
      type = types.str;
      description = "Sandbox engine to pass to security context object";
      default = "com.nixpak";
    };
    appId = mkOption {
      type = types.str;
      description = "App id to pass to security context object";
      default = config.flatpak.appId;
    };
  };
}
