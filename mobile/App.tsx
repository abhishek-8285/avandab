import 'react-native-gesture-handler';
import './src/i18n';
import React, { useState, useEffect, useCallback } from 'react';
import { StatusBar } from 'react-native';
import AsyncStorage from '@react-native-async-storage/async-storage';
import { SafeAreaProvider } from 'react-native-safe-area-context';
import { useFonts } from 'expo-font';
import { MaterialCommunityIcons, Ionicons } from '@expo/vector-icons';
import { DefaultTheme, NavigationContainer } from '@react-navigation/native';
import { createNativeStackNavigator } from '@react-navigation/native-stack';
import { QueryClientProvider } from '@tanstack/react-query';
import { SplashScreen } from './src/components/SplashScreen';
import { GetStartedScreen } from './src/components/GetStartedScreen';
import { OnboardingOverviewScreen } from './src/components/OnboardingOverviewScreen';
import { BookingScheduleScreen } from './src/components/BookingScheduleScreen';
import { LoginScreen } from './src/components/LoginScreen';
import { RegisterScreen } from './src/components/RegisterScreen';
import { ForgotPasswordScreen } from './src/components/ForgotPasswordScreen';
import { DeliveryVerificationScreen } from './src/components/DeliveryVerificationScreen';
import { ActiveNavigationScreen } from './src/components/ActiveNavigationScreen';
import { ExpenseScreen } from './src/components/ExpenseScreen';
import { ProfileScreen } from './src/components/ProfileScreen';
import { IssuesScreen } from './src/components/IssuesScreen';
import { Analytics } from './src/services/analytics';
import { startNetworkWatcher, stopNetworkWatcher } from './src/services/syncEngine';
import { OfflineQueue } from './src/services/offlineQueue';
import ConsentManager from './src/services/consentManager';
import { NoticeHost } from './src/components/system/NoticeHost';
import { useLanguageStore } from './src/stores/languageStore';
import { NotificationService } from './src/services/notificationService';
import { CrashReporter } from './src/services/crashReporter';
import { ErrorBoundary } from './src/components/ErrorBoundary';
import { ManagerShell } from './src/screens/manager/ManagerShell';
import { QRDemoScreen } from './src/components/QRDemoScreen';
import { useAuthStore } from './src/stores/authStore';
import { teardownDriverSession } from './src/services/sessionLifecycle';
import { notify } from './src/stores/noticeStore';
import { DriverOnboardingScreen } from './src/features/driver-onboarding/screens/DriverOnboardingScreen';
import { DocumentVaultScreen } from './src/features/document-upload/screens/DocumentVaultScreen';
import { SupportScreen } from './src/components/SupportScreen';
import { Trip } from './src/types/api';
import { MainScreen } from './src/features/shell/screens/MainScreen';
import { queryClient } from './src/features/shell/queryClient';

type AuthStackParamList = {
  GetStarted: undefined;
  OnboardingOverview: undefined;
  BookingSchedule: undefined;
  Login: undefined;
  Register: undefined;
  ForgotPassword: undefined;
  QRDemo: undefined;
};

type DriverStackParamList = {
  Main: undefined;
  FirstTimeSetup: undefined;
  ActiveNavigation: { tripId: string; trip?: Trip } | undefined;
  DeliveryVerification: { tripId: string } | undefined;
  Expenses: { tripId?: string } | undefined;
  Profile: undefined;
  DocumentVault: undefined;
  Support: undefined;
  Issues: { tripId?: string } | undefined;
};

const NativeStack = createNativeStackNavigator<AuthStackParamList & DriverStackParamList>();

function FirstTimeSetupRoute({ navigation }: { navigation: any }) {
  const token = useAuthStore((s) => s.token);
  const user = useAuthStore((s) => s.user);
  return (
    <DriverOnboardingScreen
      token={token || undefined}
      user={user || undefined}
      onComplete={async () => {
        await AsyncStorage.setItem('@avandab_setup_completed', 'true');
        navigation.navigate('Main');
      }}
    />
  );
}

function AuthStack() {
  return (
    <NativeStack.Navigator initialRouteName="Login" screenOptions={{ headerShown: false }}>
      <NativeStack.Screen name="Login">
        {({ navigation }) => (
          <LoginScreen
            onLoginSuccess={() => {}}
            onForgotPassword={() => navigation.navigate('ForgotPassword')}
            onRegisterLink={() => navigation.navigate('Register')}
            onOpenIntro={() => navigation.navigate('GetStarted')}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="GetStarted">
        {({ navigation }) => (
          <GetStartedScreen
            onGetStarted={() => navigation.navigate('OnboardingOverview')}
            onSignIn={() => navigation.navigate('Login')}
            onOpenQRDemo={() => navigation.navigate('QRDemo')}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="QRDemo">
        {() => <QRDemoScreen />}
      </NativeStack.Screen>
      <NativeStack.Screen name="OnboardingOverview">
        {({ navigation }) => (
          <OnboardingOverviewScreen
            onNext={() => navigation.navigate('BookingSchedule')}
            onSkip={() => navigation.navigate('Login')}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="BookingSchedule">
        {({ navigation }) => (
          <BookingScheduleScreen
            onNext={() => navigation.navigate('Login')}
            onBack={() => navigation.goBack()}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="Register">
        {({ navigation }) => (
          <RegisterScreen
            onRegisterSuccess={() => {}}
            onBackToLogin={() => navigation.navigate('Login')}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="ForgotPassword">
        {({ navigation }) => (
          <ForgotPasswordScreen onBackToLogin={() => navigation.navigate('Login')} />
        )}
      </NativeStack.Screen>
    </NativeStack.Navigator>
  );
}

function DriverStack() {
  return (
    <NativeStack.Navigator screenOptions={{ headerShown: false }}>
      <NativeStack.Screen name="Main">
        {({ navigation }) => (
          <MainScreen
            onOpenSetup={() => navigation.navigate('FirstTimeSetup')}
            onStartNav={(trip) => navigation.navigate('ActiveNavigation', { tripId: trip.id, trip })}
            onOpenExpenses={(tripId) => navigation.navigate('Expenses', { tripId })}
            onOpenProfile={() => navigation.navigate('Profile')}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="FirstTimeSetup">
        {({ navigation }) => (
          <FirstTimeSetupRoute navigation={navigation} />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="ActiveNavigation">
        {({ navigation, route }) => (
          <ActiveNavigationScreen
            tripId={route.params?.tripId}
            trip={route.params?.trip}
            onArriveAtStop={() => {
              if (!route.params?.tripId) {
                notify({ title: 'No Trip Selected', message: 'Open a trip from the trip list first.', tone: 'warning' });
                return;
              }
              navigation.navigate('DeliveryVerification', { tripId: route.params.tripId });
            }}
            onMenuToggle={() => navigation.navigate('Main')}
            onOpenSupport={() => navigation.navigate('Support')}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="DeliveryVerification">
        {({ navigation, route }) => (
          <DeliveryVerificationScreen
            tripId={route.params?.tripId}
            onComplete={() => navigation.navigate('Main')}
            onBack={() => navigation.goBack()}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="Issues">
        {({ navigation, route }) => (
          <IssuesScreen tripId={route.params?.tripId} onBack={() => navigation.goBack()} />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="Profile">
        {({ navigation }) => (
          <ProfileScreen
            onBack={() => navigation.goBack()}
            onSignOut={signOutAndTearDown}
            onOpenDocumentVault={() => navigation.navigate('DocumentVault')}
            onOpenSupport={() => navigation.navigate('Support')}
            onOpenIssues={() => navigation.navigate('Issues', {})}
          />
        )}
      </NativeStack.Screen>
      <NativeStack.Screen name="DocumentVault">
        {({ navigation }) => <DocumentVaultScreen onBack={() => navigation.goBack()} />}
      </NativeStack.Screen>
      <NativeStack.Screen name="Support">
        {({ navigation }) => <SupportScreen onBack={() => navigation.goBack()} />}
      </NativeStack.Screen>
      <NativeStack.Screen name="Expenses">
        {({ navigation, route }) => (
          <ExpenseScreen
            tripId={route.params?.tripId}
            onComplete={() => navigation.navigate('Main')}
            onBack={() => navigation.goBack()}
          />
        )}
      </NativeStack.Screen>
    </NativeStack.Navigator>
  );
}

type ManagerStackParamList = {
  ManagerHome: undefined;
};

const ManagerNativeStack = createNativeStackNavigator<ManagerStackParamList>();

function ManagerStack() {
  return (
    <ManagerNativeStack.Navigator screenOptions={{ headerShown: false }}>
      <ManagerNativeStack.Screen name="ManagerHome" component={ManagerShell} />
    </ManagerNativeStack.Navigator>
  );
}

const navTheme = {
  ...DefaultTheme,
  dark: false,
  colors: {
    ...DefaultTheme.colors,
    primary: '#008069',
    background: '#075e54',
    card: '#075e54',
    text: '#ffffff',
    border: '#075e54',
    notification: '#25d366',
  },
};

// Single sign-out path: every live listener/GPS task is torn down before the
// session is cleared, so nothing keeps tracking after logout.
function signOutAndTearDown() {
  teardownDriverSession();
  useAuthStore.getState().logout();
}

export default function App() {
  const { isAuthenticated, isLoading, loadSession, activeMode, token } = useAuthStore();
  const [fontsLoaded, fontError] = useFonts({
    ...MaterialCommunityIcons.font,
    ...Ionicons.font,
  });
  const [splashDone, setSplashDone] = useState(false);
  const handleSplashFinish = useCallback(() => setSplashDone(true), []);

  useEffect(() => {
    CrashReporter.init();
    Analytics.init().catch(() => {});
    loadSession();
    useLanguageStore.getState().loadLanguage();
    OfflineQueue.init().catch(() => {});
    ConsentManager.init().catch(() => {});
    NotificationService.init().catch(() => {});
  }, [loadSession]);

  useEffect(() => {
    if (isAuthenticated) {
      startNetworkWatcher();
      return () => {
        stopNetworkWatcher();
      };
    }
    if (!isLoading) {
      // Every logout path (button or 401 expiry) tears down live session work.
      teardownDriverSession();
    }
    return undefined;
  }, [isAuthenticated, isLoading]);

  // A cold start asks for notification permission before the session is
  // restored, so syncPushToken() ran with no bearer token. Register the
  // device once auth exists (login + restored session).
  useEffect(() => {
    if (!isAuthenticated || !token) return;
    let cancelled = false;
    NotificationService.init()
      .then((granted) => {
        if (granted && !cancelled) return NotificationService.syncPushToken();
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [isAuthenticated, token]);

  if (isLoading || (!fontsLoaded && !fontError && !splashDone)) {
    return <SplashScreen onFinish={handleSplashFinish} />;
  }

  return (
    <ErrorBoundary>
      <SafeAreaProvider style={{ backgroundColor: '#075e54' }}>
        <QueryClientProvider client={queryClient}>
          <StatusBar barStyle="light-content" backgroundColor="#075e54" />
          <NavigationContainer theme={navTheme}>
            {isAuthenticated ? (
              activeMode === 'manager' ? (
                <ManagerStack />
              ) : (
                <DriverStack />
              )
            ) : (
              <AuthStack />
            )}
          </NavigationContainer>
          <NoticeHost />
        </QueryClientProvider>
      </SafeAreaProvider>
    </ErrorBoundary>
  );
}
