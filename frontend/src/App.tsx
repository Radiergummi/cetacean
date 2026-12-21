import { AddAnnotationDialog } from "./components/annotations/AddAnnotationButton";
import AtomFeedLink from "./components/AtomFeedLink";
import ConnectionStatus, { ResourceSyncWarning } from "./components/ConnectionStatus";
import { ConnectionTracker } from "./components/ConnectionTracker";
import ErrorBoundary from "./components/ErrorBoundary";
import Footer from "./components/Footer";
import { LoadingDetail } from "./components/LoadingSkeleton";
import PerResource from "./components/PerResource";
import { GlobalSearch, type GlobalSearchHandle } from "./components/search";
import ShortcutsHelp from "./components/ShortcutsHelp";
import ShortcutTooltip from "./components/ShortcutTooltip";
import ThemeToggle from "./components/ThemeToggle";
import { Toaster } from "./components/ui/sonner";
import { AuthProvider } from "./hooks/AuthProvider";
import { useAuth } from "./hooks/useAuth";
import { useHotkeys } from "./hooks/useHotkeys";
import { useRecommendations } from "./hooks/useRecommendations";
import { useSubmitShortcut } from "./hooks/useSubmitShortcut";
import { basePath } from "./lib/basePath";
import { queryClient } from "./lib/queryClient";
import { navigationShortcuts } from "./lib/shortcuts";
import { QueryClientProvider } from "@tanstack/react-query";
import { ReactQueryDevtools } from "@tanstack/react-query-devtools";
import { Keyboard, Lightbulb, Menu, X } from "lucide-react";
import type React from "react";
import { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { BrowserRouter, Link, Route, Routes, useLocation, useNavigate } from "react-router-dom";

const ClusterOverview = lazy(() => import("./pages/ClusterOverview"));
const ErrorIndex = lazy(() => import("./pages/ErrorIndex"));
const History = lazy(() => import("./pages/History"));
const Annotations = lazy(() => import("./pages/Annotations"));
const AnnotationTags = lazy(() => import("./pages/AnnotationTags"));
const AnnotationDetail = lazy(() => import("./pages/AnnotationDetail"));
const ImageSBOMPage = lazy(() => import("./pages/ImageSBOMPage"));
const ImageDockerfilePage = lazy(() => import("./pages/ImageDockerfilePage"));
const ErrorCodeDetail = lazy(() => import("./pages/ErrorCodeDetail"));
const ConfigDetail = lazy(() => import("./pages/ConfigDetail"));
const ConfigList = lazy(() => import("./pages/ConfigList"));
const NetworkDetail = lazy(() => import("./pages/NetworkDetail"));
const NetworkList = lazy(() => import("./pages/NetworkList"));
const PortList = lazy(() => import("./pages/PortList"));
const NodeDetail = lazy(() => import("./pages/NodeDetail"));
const NodeList = lazy(() => import("./pages/NodeList"));
const NotFound = lazy(() => import("./pages/NotFound"));
const PluginDetail = lazy(() => import("./pages/PluginDetail"));
const PluginList = lazy(() => import("./pages/PluginList"));
const SearchPage = lazy(() => import("./pages/SearchPage"));
const SecretDetail = lazy(() => import("./pages/SecretDetail"));
const SecretEntryPage = lazy(() => import("./pages/SecretEntryPage"));
const SecretList = lazy(() => import("./pages/SecretList"));
const ServiceDetail = lazy(() => import("./pages/ServiceDetail"));
const ServiceList = lazy(() => import("./pages/ServiceList"));
const ServiceSubResource = lazy(() => import("./pages/ServiceSubResource"));
const StackDetail = lazy(() => import("./pages/StackDetail"));
const StackList = lazy(() => import("./pages/StackList"));
const SwarmPage = lazy(() => import("./pages/SwarmPage"));
const TaskDetail = lazy(() => import("./pages/TaskDetail"));
const TaskList = lazy(() => import("./pages/TaskList"));
const MetricsConsole = lazy(() => import("./pages/MetricsConsole"));
const Topology = lazy(() => import("./pages/Topology"));
const RecommendationsPage = lazy(() => import("./pages/RecommendationsPage"));
const VolumeDetail = lazy(() => import("./pages/VolumeDetail"));
const VolumeList = lazy(() => import("./pages/VolumeList"));
const ProfilePage = lazy(() => import("./pages/ProfilePage"));
const Licenses = lazy(() => import("./pages/Licenses"));

export function Layout({ children }: { children: React.ReactNode }) {
  const [menuOpen, setMenuOpen] = useState(false);
  const { pathname } = useLocation();
  const [menuPathname, setMenuPathname] = useState(pathname);

  // Any navigation closes the menu, including back and forward, which never
  // pass through its links.
  if (pathname !== menuPathname) {
    setMenuPathname(pathname);
    setMenuOpen(false);
  }

  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const navigate = useNavigate();
  const searchRef = useRef<GlobalSearchHandle>(null);

  useEffect(() => {
    const handler = () => setShortcutsOpen(true);
    window.addEventListener("cetacean:show-shortcuts", handler);
    return () => window.removeEventListener("cetacean:show-shortcuts", handler);
  }, []);

  const [annotating, setAnnotating] = useState(false);

  useEffect(() => {
    const handler = () => setAnnotating(true);
    window.addEventListener("cetacean:add-annotation", handler);
    return () => window.removeEventListener("cetacean:add-annotation", handler);
  }, []);

  useSubmitShortcut();
  useHotkeys({
    "?": useCallback(() => setShortcutsOpen((o) => !o), []),
    "/": useCallback(() => searchRef.current?.open(), []),
    Escape: useCallback(() => {
      if (shortcutsOpen) {
        setShortcutsOpen(false);
      } else {
        navigate(-1);
      }
    }, [shortcutsOpen, navigate]),
    // Built from the shared list so a chord cannot exist without the `?`
    // overlay listing it. useHotkeys reads its map through a ref, so these
    // need no stable identity.
    ...Object.fromEntries(
      navigationShortcuts.map(({ keys, path }) => [keys.join(" "), () => navigate(path)]),
    ),
  });

  return (
    <div className="min-h-screen bg-background">
      <AtomFeedLink />
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-50 focus:rounded-md focus:bg-background focus:px-4 focus:py-2 focus:text-sm focus:font-medium focus:shadow-lg focus:ring-2 focus:ring-ring"
      >
        Skip to main content
      </a>
      <nav className="sticky top-0 z-30 border-b bg-background/80 backdrop-blur-sm">
        <div className="mx-auto max-w-7xl px-4 sm:px-6 lg:px-8">
          <div className="relative flex h-12 items-center justify-between">
            <div className="flex items-center gap-3">
              <Link
                to="/"
                className="text-base font-semibold tracking-tight"
              >
                Cetacean
              </Link>

              <span className="hidden text-border sm:block">|</span>

              <span className="hidden sm:block">
                <ConnectionStatus />
              </span>
            </div>

            <GlobalSearch
              ref={searchRef}
              className="order-last lg:order-0 lg:mx-auto"
            />

            <div className="ml-auto flex items-center gap-3 lg:ml-0">
              <ShortcutTooltip keys={["?"]}>
                <button
                  type="button"
                  className="inline-flex size-8 cursor-pointer items-center justify-center rounded-md transition hover:bg-muted"
                  onClick={() => setShortcutsOpen(true)}
                  aria-label="Keyboard shortcuts"
                >
                  <Keyboard className="size-4" />
                </button>
              </ShortcutTooltip>
              <RecommendationsIndicator />
              <ThemeToggle />
              <UserBadge />

              <button
                type="button"
                className="inline-flex size-8 items-center justify-center rounded-md transition hover:bg-muted lg:hidden"
                onClick={() => setMenuOpen(!menuOpen)}
                aria-label="Toggle menu"
              >
                {menuOpen ? <X className="size-5 text-sm" /> : <Menu className="size-5 text-sm" />}
              </button>
            </div>
          </div>

          <div className="-mb-px hidden h-10 items-center justify-center gap-1 lg:flex">
            <NavLinks />
          </div>

          {menuOpen && (
            <div className="flex w-full flex-col gap-1 py-3 lg:hidden">
              <NavLinks onNavigate={() => setMenuOpen(false)} />
            </div>
          )}
        </div>
      </nav>
      <main
        id="main-content"
        className="mx-auto max-w-7xl px-4 py-6 pb-24 sm:px-6 lg:px-8"
      >
        <ResourceSyncWarning />
        <ErrorBoundary>{children}</ErrorBoundary>
      </main>
      <Footer />
      {shortcutsOpen && <ShortcutsHelp onClose={() => setShortcutsOpen(false)} />}
      {annotating && (
        <AddAnnotationDialog
          open
          onOpenChange={setAnnotating}
        />
      )}
    </div>
  );
}

function RecommendationsIndicator() {
  const { total } = useRecommendations();
  const navigate = useNavigate();

  return (
    <ShortcutTooltip keys={["g", "r"]}>
      <button
        type="button"
        className="relative inline-flex size-8 cursor-pointer items-center justify-center rounded-md transition hover:bg-muted"
        onClick={() => navigate("/recommendations")}
        aria-label="Recommendations"
      >
        <Lightbulb className="size-4" />
        {total > 0 && (
          <span className="absolute -top-1 -right-1 flex size-4 items-center justify-center rounded-full bg-status-warning text-[10px] font-bold text-status-foreground">
            {total > 99 ? "99" : total}
          </span>
        )}
      </button>
    </ShortcutTooltip>
  );
}

function NavLinks({ onNavigate }: { onNavigate?: (() => void) | undefined }) {
  const location = useLocation();
  const links = [
    { to: "/nodes", label: "Nodes", keys: ["g", "n"] },
    { to: "/stacks", label: "Stacks", keys: ["g", "k"] },
    { to: "/services", label: "Services", keys: ["g", "s"] },
    { to: "/tasks", label: "Tasks", keys: ["g", "a"] },
    { to: "/configs", label: "Configs", keys: ["g", "c"] },
    { to: "/secrets", label: "Secrets", keys: ["g", "x"] },
    { to: "/networks", label: "Networks", keys: ["g", "w"] },
    { to: "/volumes", label: "Volumes", keys: ["g", "v"] },
    { to: "/plugins", label: "Plugins", keys: ["g", "p"] },
    { to: "/swarm", label: "Swarm", keys: ["g", "i"] },
    { to: "/topology", label: "Topology", keys: ["g", "t"] },
    { to: "/metrics", label: "Metrics", keys: ["g", "m"] },
  ];
  return (
    <>
      {links.map(({ label, to, keys }) => {
        const active = location.pathname === to || location.pathname.startsWith(to + "/");
        return (
          <ShortcutTooltip
            key={to}
            keys={keys}
          >
            <Link
              to={to}
              onClick={onNavigate}
              aria-current={active ? "page" : undefined}
              className="py-2.5 text-sm text-muted-foreground transition-colors hover:text-foreground aria-[current=page]:font-medium aria-[current=page]:text-foreground lg:border-b-2 lg:border-transparent lg:px-3 lg:aria-[current=page]:border-foreground"
            >
              {label}
            </Link>
          </ShortcutTooltip>
        );
      })}
    </>
  );
}

function UserBadge() {
  const { identity, loading } = useAuth();
  if (loading || !identity || identity.provider === "none") {
    return null;
  }
  return (
    <Link
      to="/profile"
      className="hidden max-w-32 truncate text-sm text-muted-foreground transition-colors hover:text-foreground sm:block"
    >
      {identity.displayName || identity.email || identity.subject}
    </Link>
  );
}

export default function App() {
  return (
    <BrowserRouter basename={basePath}>
      <QueryClientProvider client={queryClient}>
        <AuthProvider>
          <ConnectionTracker>
            <Toaster
              theme="system"
              richColors
              position="bottom-right"
              toastOptions={{ duration: 8000 }}
            />
            <Layout>
              <Suspense fallback={<LoadingDetail />}>
                <Routes>
                  <Route
                    path="/"
                    element={<ClusterOverview />}
                  />
                  <Route
                    path="/nodes"
                    element={<NodeList />}
                  />
                  <Route
                    path="/nodes/:id"
                    element={
                      <PerResource>
                        <NodeDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/stacks"
                    element={<StackList />}
                  />
                  <Route
                    path="/stacks/:name"
                    element={
                      <PerResource>
                        <StackDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/services"
                    element={<ServiceList />}
                  />
                  <Route
                    path="/services/:id"
                    element={
                      <PerResource>
                        <ServiceDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/services/:id/sbom"
                    element={
                      <PerResource>
                        <ImageSBOMPage kind="service" />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/services/:id/dockerfile"
                    element={
                      <PerResource>
                        <ImageDockerfilePage kind="service" />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/tasks/:id/dockerfile"
                    element={
                      <PerResource>
                        <ImageDockerfilePage kind="task" />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/tasks/:id/sbom"
                    element={
                      <PerResource>
                        <ImageSBOMPage kind="task" />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/services/:id/:subResource"
                    element={
                      <PerResource>
                        <ServiceSubResource />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/tasks"
                    element={<TaskList />}
                  />
                  <Route
                    path="/tasks/:id"
                    element={
                      <PerResource>
                        <TaskDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/configs"
                    element={<ConfigList />}
                  />
                  <Route
                    path="/configs/:id"
                    element={
                      <PerResource>
                        <ConfigDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/secrets"
                    element={<SecretList />}
                  />
                  <Route
                    path="/secrets/new"
                    element={<SecretEntryPage />}
                  />
                  <Route
                    path="/secrets/:id"
                    element={
                      <PerResource>
                        <SecretDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/networks"
                    element={<NetworkList />}
                  />
                  <Route
                    path="/ports"
                    element={<PortList />}
                  />
                  <Route
                    path="/networks/:id"
                    element={
                      <PerResource>
                        <NetworkDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/volumes"
                    element={<VolumeList />}
                  />
                  <Route
                    path="/volumes/:name"
                    element={
                      <PerResource>
                        <VolumeDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/plugins"
                    element={<PluginList />}
                  />
                  <Route
                    path="/plugins/:name"
                    element={
                      <PerResource>
                        <PluginDetail />
                      </PerResource>
                    }
                  />
                  <Route
                    path="/swarm"
                    element={<SwarmPage />}
                  />
                  <Route
                    path="/metrics"
                    element={<MetricsConsole />}
                  />
                  <Route
                    path="/topology"
                    element={<Topology />}
                  />
                  <Route
                    path="/history"
                    element={<History />}
                  />
                  <Route
                    path="/annotations"
                    element={<Annotations />}
                  />
                  <Route
                    path="/annotations/tags"
                    element={<AnnotationTags />}
                  />
                  <Route
                    path="/annotations/:id"
                    element={<AnnotationDetail />}
                  />
                  <Route
                    path="/recommendations"
                    element={<RecommendationsPage />}
                  />
                  <Route
                    path="/search"
                    element={<SearchPage />}
                  />
                  <Route
                    path="/licenses"
                    element={<Licenses />}
                  />
                  <Route
                    path="/api/errors"
                    element={<ErrorIndex />}
                  />
                  <Route
                    path="/api/errors/:code"
                    element={<ErrorCodeDetail />}
                  />
                  <Route
                    path="/profile"
                    element={<ProfilePage />}
                  />
                  <Route
                    path="*"
                    element={<NotFound />}
                  />
                </Routes>
              </Suspense>
            </Layout>
          </ConnectionTracker>
        </AuthProvider>
        {import.meta.env.DEV && <ReactQueryDevtools initialIsOpen={false} />}
      </QueryClientProvider>
    </BrowserRouter>
  );
}
