# SPDX-License-Identifier: GPL-3.0-or-later
#
# NixOS module for keylight-hap.
#
#   {
#     imports = [ inputs.keylight-hap.nixosModules.default ];
#     services.keylight-hap = {
#       enable = true;
#       openFirewall = true;
#     };
#   }

{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.keylight-hap;
in
{
  options.services.keylight-hap = {
    enable = lib.mkEnableOption "keylight-hap — Elgato Key Light to HomeKit bridge";

    package = lib.mkOption {
      type = lib.types.package;
      default =
        pkgs.keylight-hap
          or (throw "services.keylight-hap.package is unset. Set it explicitly, e.g. `services.keylight-hap.package = inputs.keylight-hap.packages.\${pkgs.stdenv.hostPlatform.system}.default;`.");
      defaultText = lib.literalExpression "pkgs.keylight-hap";
      description = "The keylight-hap package providing /bin/keylight-hap.";
    };

    bridgeName = lib.mkOption {
      type = lib.types.str;
      default = "keylight-hap";
      description = "Name shown in iOS during HomeKit pairing.";
    };

    bindAddr = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "Optional IP/host to bind the HAP TCP listener to (empty = all interfaces).";
    };

    port = lib.mkOption {
      type = lib.types.port;
      default = 0;
      description = "HAP TCP port. 0 = ephemeral (OS-assigned). Pin a port if the firewall needs a fixed hole.";
    };

    interfaces = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = ''
        Optional list of network interface names to restrict mDNS discovery,
        HomeKit mDNS advertisement, and openFirewall rules to. Empty means
        all multicast interfaces.
      '';
    };

    pollInterval = lib.mkOption {
      type = lib.types.str;
      default = "20s";
      description = "How often to poll each light to reflect out-of-band changes in HomeKit.";
    };

    discoveryTimeout = lib.mkOption {
      type = lib.types.str;
      default = "5s";
      description = "mDNS browse window per discovery attempt at startup.";
    };

    stateDir = lib.mkOption {
      type = lib.types.str;
      default = "/var/lib/keylight-hap";
      description = ''
        Directory where the HAP server persists pairing keys + the generated
        PIN. Delete to factory-reset HomeKit pairing. Must reside under
        /var/lib/keylight-hap (the StateDirectory) to be writable under
        ProtectSystem=strict.
      '';
    };

    debug = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Enable verbose HAP debug logging (logs raw protocol payloads).";
    };

    user = lib.mkOption {
      type = lib.types.str;
      default = "keylight-hap";
      description = "System user the daemon runs as.";
    };

    group = lib.mkOption {
      type = lib.types.str;
      default = "keylight-hap";
      description = "System group the daemon runs as.";
    };

    openFirewall = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = ''
        Open the HAP TCP port (when pinned) and mDNS UDP 5353 in the firewall.
        HomeKit needs inbound UDP/5353 for iPhones to discover the bridge. When
        `interfaces` is non-empty, rules are scoped to those interfaces.
      '';
    };

    unifiKick = {
      enable = lib.mkEnableOption "UniFi Wi-Fi client kick recovery for unreachable Key Lights";

      url = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "UniFi controller base URL (e.g. https://[::1]:8443).";
      };

      site = lib.mkOption {
        type = lib.types.str;
        default = "default";
        description = "UniFi site name.";
      };

      user = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "UniFi username.";
      };

      passwordFile = lib.mkOption {
        type = lib.types.nullOr lib.types.path;
        default = null;
        description = "Path to UniFi password file loaded via systemd LoadCredential.";
      };

      insecureSkipVerify = lib.mkOption {
        type = lib.types.bool;
        default = false;
        description = "Skip TLS verification when talking to the UniFi controller.";
      };

      after = lib.mkOption {
        type = lib.types.str;
        default = "5m";
        description = "Continuous poll failure duration before attempting a UniFi kick.";
      };

      cooldown = lib.mkOption {
        type = lib.types.str;
        default = "30m";
        description = "Minimum interval between UniFi kicks per light.";
      };

      minUptime = lib.mkOption {
        type = lib.types.str;
        default = "2m";
        description = "Minimum UniFi client association uptime before kicking.";
      };
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = lib.optionals cfg.unifiKick.enable [
      {
        assertion = cfg.unifiKick.url != "";
        message = "services.keylight-hap.unifiKick.url must be set when unifiKick.enable is true.";
      }
      {
        assertion = cfg.unifiKick.user != "";
        message = "services.keylight-hap.unifiKick.user must be set when unifiKick.enable is true.";
      }
      {
        assertion = cfg.unifiKick.passwordFile != null;
        message = "services.keylight-hap.unifiKick.passwordFile must be set when unifiKick.enable is true.";
      }
    ];
    users.users.${cfg.user} = {
      isSystemUser = true;
      inherit (cfg) group;
      description = "keylight-hap daemon user";
    };
    users.groups.${cfg.group} = { };

    systemd.services.keylight-hap = {
      description = "Elgato Key Light to HomeKit bridge";
      wants = [ "network-online.target" ];
      after = [ "network-online.target" ];
      wantedBy = [ "multi-user.target" ];

      serviceConfig = {
        ExecStart = lib.escapeShellArgs (
          [
            "${cfg.package}/bin/keylight-hap"
            "--bridge-name"
            cfg.bridgeName
            "--port"
            (toString cfg.port)
            "--poll-interval"
            cfg.pollInterval
            "--discovery-timeout"
            cfg.discoveryTimeout
            "--state-dir"
            cfg.stateDir
          ]
          ++ lib.optionals (cfg.bindAddr != "") [
            "--bind"
            cfg.bindAddr
          ]
          ++ lib.optionals (cfg.interfaces != [ ]) [
            "--iface"
            (lib.concatStringsSep "," cfg.interfaces)
          ]
          ++ lib.optional cfg.debug "--debug"
          ++ lib.optionals cfg.unifiKick.enable (
            [
              "--unifi-kick"
              "--unifi-url"
              cfg.unifiKick.url
              "--unifi-site"
              cfg.unifiKick.site
              "--unifi-user"
              cfg.unifiKick.user
              "--unifi-password-file"
              "/run/credentials/keylight-hap.service/unifi-password"
              "--unifi-kick-after"
              cfg.unifiKick.after
              "--unifi-kick-cooldown"
              cfg.unifiKick.cooldown
              "--unifi-min-uptime"
              cfg.unifiKick.minUptime
            ]
            ++ lib.optional cfg.unifiKick.insecureSkipVerify "--unifi-insecure-skip-verify"
          )
        );
        LoadCredential = lib.optionals cfg.unifiKick.enable [
          "unifi-password:${toString cfg.unifiKick.passwordFile}"
        ];
        User = cfg.user;
        Group = cfg.group;
        Restart = "on-failure";
        RestartSec = "5s";
        StateDirectory = "keylight-hap";
        StateDirectoryMode = "0700";

        # Hardening. AF_NETLINK is REQUIRED: Go's net.Interfaces() (used by the
        # hap mDNS responder) needs it, or the bridge advertises on zero
        # interfaces and is invisible to iPhones — silently.
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectKernelLogs = true;
        ProtectControlGroups = true;
        ProtectClock = true;
        ProtectHostname = true;
        ProtectProc = "invisible";
        RestrictAddressFamilies = [
          "AF_INET"
          "AF_INET6"
          "AF_UNIX"
          "AF_NETLINK"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [
          "@system-service"
          "~@privileged"
        ];
      };
    };

    networking.firewall = lib.mkIf cfg.openFirewall (
      if cfg.interfaces != [ ] then
        {
          interfaces = lib.genAttrs cfg.interfaces (_: {
            allowedUDPPorts = [ 5353 ];
            allowedTCPPorts = lib.optional (cfg.port != 0) cfg.port;
          });
        }
      else
        {
          allowedUDPPorts = [ 5353 ];
          allowedTCPPorts = lib.optional (cfg.port != 0) cfg.port;
        }
    );
  };
}
